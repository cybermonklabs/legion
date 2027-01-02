//go:build testhooks

package apitest

type RefusedWrite struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}
