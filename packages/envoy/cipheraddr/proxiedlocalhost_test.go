package cipheraddr

import (
	"errors"
	"net/url"
	"strings"
	"testing"

	"golang.org/x/net/http/httpproxy"
)

func TestAnAddressOfThisMachineThatGoSendsToAProxyIsRefused(t *testing.T) {
	t.Parallel()
	proxyFor := (&httpproxy.Config{HTTPProxy: "http://proxy.example.test:3128"}).ProxyFunc()
	for address, want := range map[string]struct{ proxied, refused bool }{
		"http://LOCALHOST:8443":        {true, true},
		"HTTP://Localhost:8443":        {true, true},
		"http://localhost.:8443":       {true, true},
		"http://localhost..:8443":      {true, true},
		"http://localhost\u3002:8443":  {true, true},
		"http://127.0.0.1.:8443":       {true, true},
		"http://localhost:8443":        {false, false},
		"http://127.0.0.1:8443":        {false, false},
		"http://[::1]:8443":            {false, false},
		"https://LOCALHOST:8443":       {false, false},
		"http://broker.example.test":   {true, false},
		"http://localhost.example.com": {true, false},
		"http://10.0.0.7:8443":         {true, false},
	} {
		parsed, err := url.Parse(address)
		if err != nil {
			t.Fatal(err)
		}
		if proxy, err := proxyFor(parsed); err != nil || (proxy != nil) != want.proxied {
			t.Errorf("Go sends a request to %s to the proxy %v, %v; want one: %t", address, proxy, err, want.proxied)
		}
		refusal := New(address).RefuseProxiedLocalhost("--url")
		if errors.Is(refusal, ErrProxiedLocalhost) != want.refused || (refusal != nil) != want.refused {
			t.Errorf("RefuseProxiedLocalhost for %s = %v, want a refusal: %t", address, refusal, want.refused)
		}
		if refusal != nil && !strings.HasPrefix(refusal.Error(), "--url is plain http ") {
			t.Errorf("the refusal of %s does not begin with its setting: %v", address, refusal)
		}
	}
}
