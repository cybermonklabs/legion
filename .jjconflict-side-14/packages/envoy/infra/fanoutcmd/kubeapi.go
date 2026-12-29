package fanoutcmd

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net/http"
	"net/url"

	"golang.org/x/oauth2"
)

type kubeAPI struct {
	endpoint  string
	transport *oauth2.Transport
}

func newKubeAPI(endpoint string, ca *x509.CertPool, tokens oauth2.TokenSource) kubeAPI {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: ca, MinVersion: tls.VersionTLS12}
	return kubeAPI{endpoint: endpoint, transport: &oauth2.Transport{Source: tokens, Base: transport}}
}

func (k kubeAPI) getDeployment(ctx context.Context, namespace, name string) (int, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, stepTimeout)
	defer cancel()
	address := "https://" + k.endpoint + "/apis/apps/v1/namespaces/" + url.PathEscape(namespace) + "/deployments/" + url.PathEscape(name)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Accept", "application/json")
	response, err := k.transport.RoundTrip(request)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode >= 300 && response.StatusCode < 400 {
		return response.StatusCode, nil, nil
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return 0, nil, err
	}
	return response.StatusCode, body, nil
}
