//go:build catchupload

package catchup

import "github.com/sjawhar/envoy/internal/bus"

// SetLoadClientDialed has cfg's replica also hand f each client it dials, before it uses the client.
func SetLoadClientDialed(cfg *Config, f func(*bus.Client)) {
	held := cfg.hooks.clientDialed
	cfg.hooks.clientDialed = func(client *bus.Client) {
		if held != nil {
			held(client)
		}
		f(client)
	}
}
