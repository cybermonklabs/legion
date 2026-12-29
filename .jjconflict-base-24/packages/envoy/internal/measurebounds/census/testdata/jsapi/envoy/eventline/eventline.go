// Package eventline stands in for Envoy's line package in the census's -jsapi test: the two entry
// points whose calls the census pairs with the sites.
package eventline

func APIError(caller, family string, answer error) {}

func APIErrorCode(caller, family string, code int) {}
