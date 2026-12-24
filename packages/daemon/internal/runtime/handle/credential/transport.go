package credential

import (
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"os"

	"github.com/sjawhar/envoy/cipherclient"
)

// Transport reads the runtime's access token and its bound proof key on each read so the issuer
// can replace the file without restarting the runtime. Only the operating system grants file access.
func Transport(path string) http.RoundTripper { return fromFile(path) }

type fromFile string

func (p fromFile) RoundTrip(request *http.Request) (*http.Response, error) {
	if p == "" {
		return nil, errors.New("set dispatch.runtime_token_file for runtime handle reads")
	}
	data, err := os.ReadFile(string(p))
	if err != nil {
		var fileErr *os.PathError
		if errors.As(err, &fileErr) {
			err = fileErr.Err
		}
		return nil, fmt.Errorf("read runtime credential file: %w", err)
	}
	var credential struct {
		AccessToken string `json:"access_token"`
		ProofKey    string `json:"dpop_key"`
	}
	if err := json.Unmarshal(data, &credential); err != nil || credential.AccessToken == "" {
		return nil, errors.New("invalid runtime credential file")
	}
	block, _ := pem.Decode([]byte(credential.ProofKey))
	if block == nil {
		return nil, errors.New("invalid runtime credential proof key")
	}
	value, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	key, ok := value.(*ecdsa.PrivateKey)
	if err != nil || !ok {
		return nil, errors.New("invalid runtime credential proof key")
	}
	outgoing := request.Clone(request.Context())
	outgoing.Header.Set("Authorization", "DPoP "+credential.AccessToken)
	return cipherclient.NewDPoPTransport(key, http.DefaultTransport).RoundTrip(outgoing)
}
