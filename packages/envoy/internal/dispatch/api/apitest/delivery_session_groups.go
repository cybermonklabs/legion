//go:build testhooks

package apitest

type ApiErrorBody struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}
