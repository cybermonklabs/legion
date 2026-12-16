package proxy

import "net/url"

// GitHubGateway is not built yet.
type GitHubGateway struct {
	URL       *url.URL
	Sources   []string
	TokenFile string
}
