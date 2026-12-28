package apicode

import "net/http"

// AssetStoreUnavailable is an asset store read that failed other than as canceled, as absent or by
// running out of time.
var AssetStoreUnavailable = server("ASSET_STORE_UNAVAILABLE", http.StatusBadGateway, "The retained asset store failed to read the asset, other than by holding no such asset, by the request being cancelled, or by running out of time.")
