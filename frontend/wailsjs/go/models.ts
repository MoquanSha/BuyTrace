export namespace model {
	
	export class AccountStatus {
	    platform: string;
	    hasProfile: boolean;
	    lastSyncAt: string;
	    lastStatus: string;
	    lastMessage: string;
	    orderCount: number;
	
	    static createFrom(source: any = {}) {
	        return new AccountStatus(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.platform = source["platform"];
	        this.hasProfile = source["hasProfile"];
	        this.lastSyncAt = source["lastSyncAt"];
	        this.lastStatus = source["lastStatus"];
	        this.lastMessage = source["lastMessage"];
	        this.orderCount = source["orderCount"];
	    }
	}
	export class AddressGroup {
	    fp: string;
	    groupKey: string;
	    fps?: string[];
	    alias: string;
	    region: string;
	    recipient: string;
	    label: string;
	    itemCount: number;
	    orderCount: number;
	
	    static createFrom(source: any = {}) {
	        return new AddressGroup(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.fp = source["fp"];
	        this.groupKey = source["groupKey"];
	        this.fps = source["fps"];
	        this.alias = source["alias"];
	        this.region = source["region"];
	        this.recipient = source["recipient"];
	        this.label = source["label"];
	        this.itemCount = source["itemCount"];
	        this.orderCount = source["orderCount"];
	    }
	}
	export class MonthlyStat {
	    month: string;
	    orderCount: number;
	    totalAmount: number;
	    effectiveAmount: number;
	
	    static createFrom(source: any = {}) {
	        return new MonthlyStat(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.month = source["month"];
	        this.orderCount = source["orderCount"];
	        this.totalAmount = source["totalAmount"];
	        this.effectiveAmount = source["effectiveAmount"];
	    }
	}
	export class PlatformStat {
	    platform: string;
	    orderCount: number;
	    itemCount: number;
	    totalAmount: number;
	    effectiveAmount: number;
	
	    static createFrom(source: any = {}) {
	        return new PlatformStat(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.platform = source["platform"];
	        this.orderCount = source["orderCount"];
	        this.itemCount = source["itemCount"];
	        this.totalAmount = source["totalAmount"];
	        this.effectiveAmount = source["effectiveAmount"];
	    }
	}
	export class DashboardStats {
	    totalOrders: number;
	    totalItems: number;
	    totalAmount: number;
	    effectiveAmount: number;
	    closedAmount: number;
	    hasDemoData: boolean;
	    platforms: PlatformStat[];
	    platformCounts: Record<string, number>;
	    monthly: MonthlyStat[];
	    statusCounts: Record<string, number>;
	    addresses: AddressGroup[];
	    unaddressedItems: number;
	    unaddressedOrders: number;
	
	    static createFrom(source: any = {}) {
	        return new DashboardStats(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.totalOrders = source["totalOrders"];
	        this.totalItems = source["totalItems"];
	        this.totalAmount = source["totalAmount"];
	        this.effectiveAmount = source["effectiveAmount"];
	        this.closedAmount = source["closedAmount"];
	        this.hasDemoData = source["hasDemoData"];
	        this.platforms = this.convertValues(source["platforms"], PlatformStat);
	        this.platformCounts = source["platformCounts"];
	        this.monthly = this.convertValues(source["monthly"], MonthlyStat);
	        this.statusCounts = source["statusCounts"];
	        this.addresses = this.convertValues(source["addresses"], AddressGroup);
	        this.unaddressedItems = source["unaddressedItems"];
	        this.unaddressedOrders = source["unaddressedOrders"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class MobileServerInfo {
	    running: boolean;
	    url: string;
	    token: string;
	
	    static createFrom(source: any = {}) {
	        return new MobileServerInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.running = source["running"];
	        this.url = source["url"];
	        this.token = source["token"];
	    }
	}
	
	export class OrderItem {
	    id: number;
	    platform: string;
	    orderId: string;
	    itemIndex: number;
	    title: string;
	    sku: string;
	    shopName: string;
	    price: number;
	    totalAmount: number;
	    quantity: number;
	    status: string;
	    statusCategory: string;
	    orderTime: string;
	    imageUrl: string;
	    itemUrl: string;
	    orderUrl: string;
	    addressFp: string;
	    addressRegion: string;
	    addressRecipient: string;
	    addressLabel: string;
	    orderItemCount: number;
	    orderHasPricedItems: boolean;
	    giftTitles?: string[];
	    exchangeNotes?: string[];
	    zeroOrderKind?: string;
	    originOrderId?: string;
	    userReceived: boolean;
	    userReceivedAt?: string;
	    userRefunded: boolean;
	    userRefundedAt?: string;
	    deliveryHint?: string;
	    pickupCode?: string;
	    pickupStation?: string;
	    etaDate?: string;
	    isDemo: boolean;
	    syncedAt: string;
	
	    static createFrom(source: any = {}) {
	        return new OrderItem(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.platform = source["platform"];
	        this.orderId = source["orderId"];
	        this.itemIndex = source["itemIndex"];
	        this.title = source["title"];
	        this.sku = source["sku"];
	        this.shopName = source["shopName"];
	        this.price = source["price"];
	        this.totalAmount = source["totalAmount"];
	        this.quantity = source["quantity"];
	        this.status = source["status"];
	        this.statusCategory = source["statusCategory"];
	        this.orderTime = source["orderTime"];
	        this.imageUrl = source["imageUrl"];
	        this.itemUrl = source["itemUrl"];
	        this.orderUrl = source["orderUrl"];
	        this.addressFp = source["addressFp"];
	        this.addressRegion = source["addressRegion"];
	        this.addressRecipient = source["addressRecipient"];
	        this.addressLabel = source["addressLabel"];
	        this.orderItemCount = source["orderItemCount"];
	        this.orderHasPricedItems = source["orderHasPricedItems"];
	        this.giftTitles = source["giftTitles"];
	        this.exchangeNotes = source["exchangeNotes"];
	        this.zeroOrderKind = source["zeroOrderKind"];
	        this.originOrderId = source["originOrderId"];
	        this.userReceived = source["userReceived"];
	        this.userReceivedAt = source["userReceivedAt"];
	        this.userRefunded = source["userRefunded"];
	        this.userRefundedAt = source["userRefundedAt"];
	        this.deliveryHint = source["deliveryHint"];
	        this.pickupCode = source["pickupCode"];
	        this.pickupStation = source["pickupStation"];
	        this.etaDate = source["etaDate"];
	        this.isDemo = source["isDemo"];
	        this.syncedAt = source["syncedAt"];
	    }
	}
	
	export class SearchFilter {
	    query: string;
	    platform: string;
	    statusCategory: string;
	    addressFp: string;
	    startDate: string;
	    endDate: string;
	    sortBy: string;
	    limit: number;
	    offset: number;
	    skipStats?: boolean;
	
	    static createFrom(source: any = {}) {
	        return new SearchFilter(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.query = source["query"];
	        this.platform = source["platform"];
	        this.statusCategory = source["statusCategory"];
	        this.addressFp = source["addressFp"];
	        this.startDate = source["startDate"];
	        this.endDate = source["endDate"];
	        this.sortBy = source["sortBy"];
	        this.limit = source["limit"];
	        this.offset = source["offset"];
	        this.skipStats = source["skipStats"];
	    }
	}
	export class SearchResult {
	    items: OrderItem[];
	    total: number;
	    relaxedTotal: number;
	    queryMs: number;
	    stats?: DashboardStats;
	
	    static createFrom(source: any = {}) {
	        return new SearchResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.items = this.convertValues(source["items"], OrderItem);
	        this.total = source["total"];
	        this.relaxedTotal = source["relaxedTotal"];
	        this.queryMs = source["queryMs"];
	        this.stats = this.convertValues(source["stats"], DashboardStats);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class SyncOptions {
	    incremental: boolean;
	    maxPages: number;
	    headless: boolean;
	
	    static createFrom(source: any = {}) {
	        return new SyncOptions(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.incremental = source["incremental"];
	        this.maxPages = source["maxPages"];
	        this.headless = source["headless"];
	    }
	}
	export class SystemInfo {
	    chromeFound: boolean;
	    chromePath: string;
	    dbPath: string;
	    cacheBytes: number;
	
	    static createFrom(source: any = {}) {
	        return new SystemInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.chromeFound = source["chromeFound"];
	        this.chromePath = source["chromePath"];
	        this.dbPath = source["dbPath"];
	        this.cacheBytes = source["cacheBytes"];
	    }
	}

}

