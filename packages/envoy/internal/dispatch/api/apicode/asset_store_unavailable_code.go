package apicode

import "net/http"

// AssetStoreUnavailable is an asset store read that failed.
var AssetStoreUnavailable = server("ASSET_STORE_UNAVAILABLE", http.StatusBadGateway)
