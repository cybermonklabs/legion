//go:build testhooks

package apitest

type DelegationOperation struct {
	Name, Method, Path, Kind, Event string
	Body                            map[string]any
}
