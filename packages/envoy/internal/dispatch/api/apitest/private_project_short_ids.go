//go:build testhooks

package apitest

import (
	"net/http"
)

var ShortIDOwner = DocumentCaller{Name: "the owner", Present: func(r *http.Request) { r.Header.Set("X-Dispatch-User", BrokerTestPerson) }}
