package apicode

import "net/http"

// AssetStoreBusy is a retained asset refused at the memory cap or past its fetch bound.
var AssetStoreBusy = server("ASSET_STORE_BUSY", http.StatusServiceUnavailable, "Retained assets are at the server's memory cap, or the asset store's read passed its time limit. Retry after the seconds Retry-After gives.")
