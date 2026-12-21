package apicode

import "net/http"

// AssetStoreBusy is a retained asset refused at the memory cap or past its fetch bound.
var AssetStoreBusy = server("ASSET_STORE_BUSY", http.StatusServiceUnavailable)
