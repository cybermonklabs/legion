//go:build testhooks

package apitest

type StreamedRun struct {
	Name   string
	Plan   int
	Row    int
	State  string
	Reason string
}
