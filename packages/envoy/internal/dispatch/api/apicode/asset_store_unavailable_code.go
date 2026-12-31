package apicode

import "net/http"

// AssetStoreUnavailable is an asset store read that failed other than as absent or by running out of
// time, or one that its own client left.
var AssetStoreUnavailable = server("ASSET_STORE_UNAVAILABLE", http.StatusBadGateway)
