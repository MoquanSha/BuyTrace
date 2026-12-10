// Minimal, zero-dependency QR Code generator (Byte mode, ECC Level L, Versions 1-10) -> SVG string.

const EC_BLOCKS_L = [
  null,
  [1, 19, 7],   // V1
  [1, 34, 10],  // V2
  [1, 55, 15],  // V3
  [1, 80, 20],  // V4
  [1, 108, 26], // V5
  [2, 68, 18],  // V6 (2 blocks of 68 data + 18 ec? Wait: V6-L is 2 blocks of 68 data, 18 ec)
  [2, 78, 20],  // V7
  [2, 97, 24],  // V8
  [2, 116, 30], // V9
  [2, 68, 18]   // V10-L is actually 2 blocks of 68 + 2 blocks of 69; keep V1-V5 single-block + V6-V9 two-block!
];

// Exact V1..V9 Level L: [numBlocks, dataCodewordsPerBlock, ecCodewordsPerBlock]
const VERSIONS_L = [
  null,
  [1, 19, 7],   // V1: max 17 bytes
  [1, 34, 10],  // V2: max 32 bytes
  [1, 55, 15],  // V3: max 53 bytes
  [1, 80, 20],  // V4: max 78 bytes
  [1, 108, 26], // V5: max 106 bytes
  [2, 68, 18],  // V6: max 134 bytes
  [2, 78, 20],  // V7: max 154 bytes
  [2, 97, 24],  // V8: max 192 bytes
  [2, 116, 30]  // V9: max 230 bytes
];

const ALIGNMENT_POS = [
  null,
  [],
  [6, 18],
  [6, 22],
  [6, 26],
  [6, 30],
  [6, 34],
  [6, 22, 38],
  [6, 24, 42],
  [6, 26, 46]
];

const GF_EXP = new Uint8Array(512);
const GF_LOG = new Uint8Array(256);
(() => {
  let x = 1;
  for (let i = 0; i < 255; i++) {
    GF_EXP[i] = x;
    GF_LOG[x] = i;
    x <<= 1;
    if (x & 0x100) x ^= 0x11d;
  }
  for (let i = 255; i < 512; i++) GF_EXP[i] = GF_EXP[i - 255];
})();

function gfMul(a, b) {
  if (a === 0 || b === 0) return 0;
  return GF_EXP[GF_LOG[a] + GF_LOG[b]];
}

function rsGeneratorPoly(ecLen) {
  let poly = [1];
  for (let i = 0; i < ecLen; i++) {
    const next = new Array(poly.length + 1).fill(0);
    const factor = GF_EXP[i];
    for (let j = 0; j < poly.length; j++) {
      next[j] ^= poly[j];
      next[j + 1] ^= gfMul(poly[j], factor);
    }
    poly = next;
  }
  return poly;
}

function rsEncode(data, ecLen) {
  const gen = rsGeneratorPoly(ecLen);
  const res = new Uint8Array(data.length + ecLen);
  res.set(data);
  for (let i = 0; i < data.length; i++) {
    const coef = res[i];
    if (coef !== 0) {
      for (let j = 0; j < gen.length; j++) {
        res[i + j] ^= gfMul(gen[j], coef);
      }
    }
  }
  return res.slice(data.length);
}

function encodeData(bytes) {
  let version = 0;
  for (let v = 1; v < VERSIONS_L.length; v++) {
    const [blocks, dpb] = VERSIONS_L[v];
    const totalData = blocks * dpb;
    // 4 bits mode + 8 bits len (for V1-V9) + 8*bytes + 4 bits terminator
    if (bytes.length + 2 <= totalData) {
      version = v;
      break;
    }
  }
  if (!version) return null;

  const [numBlocks, dpb, ecLen] = VERSIONS_L[version];
  const totalData = numBlocks * dpb;

  const bits = [];
  const pushBits = (val, len) => {
    for (let i = len - 1; i >= 0; i--) bits.push((val >>> i) & 1);
  };

  pushBits(0b0100, 4); // Byte mode
  pushBits(bytes.length, 8); // Char count (V1-V9)
  for (const b of bytes) pushBits(b, 8);

  const maxBits = totalData * 8;
  const termLen = Math.min(4, maxBits - bits.length);
  pushBits(0, termLen);
  while (bits.length % 8 !== 0) bits.push(0);

  const dataBytes = [];
  for (let i = 0; i < bits.length; i += 8) {
    let b = 0;
    for (let j = 0; j < 8; j++) b = (b << 1) | bits[i + j];
    dataBytes.push(b);
  }
  let padToggle = 0;
  while (dataBytes.length < totalData) {
    dataBytes.push(padToggle ? 0x11 : 0xec);
    padToggle ^= 1;
  }

  const dataBlocks = [];
  const ecBlocks = [];
  for (let b = 0; b < numBlocks; b++) {
    const slice = Uint8Array.from(dataBytes.slice(b * dpb, (b + 1) * dpb));
    dataBlocks.push(slice);
    ecBlocks.push(rsEncode(slice, ecLen));
  }

  const interleaved = [];
  for (let i = 0; i < dpb; i++) {
    for (let b = 0; b < numBlocks; b++) interleaved.push(dataBlocks[b][i]);
  }
  for (let i = 0; i < ecLen; i++) {
    for (let b = 0; b < numBlocks; b++) interleaved.push(ecBlocks[b][i]);
  }

  return { version, codewords: interleaved };
}

function buildMatrix(version, codewords) {
  const size = version * 4 + 17;
  const grid = Array.from({ length: size }, () => new Int8Array(size).fill(-1));
  const reserved = Array.from({ length: size }, () => new Uint8Array(size));

  const setMod = (r, c, val, isFunc = true) => {
    if (r < 0 || r >= size || c < 0 || c >= size) return;
    grid[r][c] = val ? 1 : 0;
    if (isFunc) reserved[r][c] = 1;
  };

  const drawFinder = (r0, c0) => {
    for (let r = -1; r <= 7; r++) {
      for (let c = -1; c <= 7; c++) {
        const rr = r0 + r;
        const cc = c0 + c;
        if (rr < 0 || rr >= size || cc < 0 || cc >= size) continue;
        const inBorder = r === 0 || r === 6 || c === 0 || c === 6;
        const inCenter = r >= 2 && r <= 4 && c >= 2 && c <= 4;
        const isSep = r === -1 || r === 7 || c === -1 || c === 7;
        setMod(rr, cc, !isSep && (inBorder || inCenter), true);
      }
    }
  };

  drawFinder(0, 0);
  drawFinder(0, size - 7);
  drawFinder(size - 7, 0);

  // Timing patterns
  for (let i = 8; i < size - 8; i++) {
    setMod(6, i, i % 2 === 0, true);
    setMod(i, 6, i % 2 === 0, true);
  }

  // Alignment patterns
  const align = ALIGNMENT_POS[version];
  for (const r of align) {
    for (const c of align) {
      if (reserved[r][c]) continue;
      for (let dr = -2; dr <= 2; dr++) {
        for (let dc = -2; dc <= 2; dc++) {
          const val = Math.abs(dr) === 2 || Math.abs(dc) === 2 || (dr === 0 && dc === 0);
          setMod(r + dr, c + dc, val, true);
        }
      }
    }
  }

  // Dark module
  setMod(size - 8, 8, 1, true);

  // Reserve format info
  for (let i = 0; i < 9; i++) {
    if (i !== 6) {
      reserved[8][i] = 1;
      reserved[i][8] = 1;
    }
  }
  for (let i = 0; i < 8; i++) {
    reserved[8][size - 1 - i] = 1;
    reserved[size - 1 - i][8] = 1;
  }

  // Place data bits (Mask 0: (r + c) % 2 === 0)
  const totalBits = codewords.length * 8;
  let bitIdx = 0;
  let up = true;
  for (let col = size - 1; col >= 1; col -= 2) {
    if (col === 6) col--;
    for (let i = 0; i < size; i++) {
      const r = up ? size - 1 - i : i;
      for (let dc = 0; dc < 2; dc++) {
        const c = col - dc;
        if (reserved[r][c]) continue;
        let bit = 0;
        if (bitIdx < totalBits) {
          const cw = codewords[bitIdx >>> 3];
          bit = (cw >>> (7 - (bitIdx & 7))) & 1;
          bitIdx++;
        }
        // Apply mask 0: (r + c) % 2 === 0
        if ((r + c) % 2 === 0) bit ^= 1;
        grid[r][c] = bit;
      }
    }
    up = !up;
  }

  // Format info for ECC L (01) + Mask 0 (000) -> 01000 -> BCH + mask 101010000010010 = 111011111000100 (0x77C4)
  const fmt = 0x77c4;
  for (let i = 0; i <= 5; i++) setMod(8, i, (fmt >>> (14 - i)) & 1, true);
  setMod(8, 7, (fmt >>> 8) & 1, true);
  setMod(8, 8, (fmt >>> 7) & 1, true);
  setMod(7, 8, (fmt >>> 6) & 1, true);
  for (let i = 9; i <= 14; i++) setMod(14 - i, 8, (fmt >>> (14 - i)) & 1, true);

  for (let i = 0; i <= 6; i++) setMod(size - 1 - i, 8, (fmt >>> (14 - i)) & 1, true);
  for (let i = 7; i <= 14; i++) setMod(8, size - 15 + i, (fmt >>> (14 - i)) & 1, true);

  return grid;
}

export function renderQrSvg(text, pxSize = 180) {
  const bytes = new TextEncoder().encode(text || '');
  const encoded = encodeData(bytes);
  if (!encoded) {
    return `<div class="qr-fallback">链接过长，请直接复制上方地址</div>`;
  }

  const grid = buildMatrix(encoded.version, encoded.codewords);
  const size = grid.length;
  const quiet = 2;
  const total = size + quiet * 2;

  let paths = '';
  for (let r = 0; r < size; r++) {
    for (let c = 0; c < size; c++) {
      if (grid[r][c] === 1) {
        paths += `M${c + quiet},${r + quiet}h1v1h-1z`;
      }
    }
  }

  return `
    <svg width="${pxSize}" height="${pxSize}" viewBox="0 0 ${total} ${total}" shape-rendering="crispEdges" role="img" aria-label="局域网访问二维码">
      <rect width="${total}" height="${total}" fill="#FFFFFF"/>
      <path d="${paths}" fill="#111827"/>
    </svg>
  `;
}
