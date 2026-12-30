package apicode

import "net/http"

// AssetStoreUnavailable is an asset store read that failed other than as canceled, as absent or by
// running out of time.
var AssetStoreUnavailable = server("ASSET_STORE_UNAVAILABLE", http.StatusBadGateway)
