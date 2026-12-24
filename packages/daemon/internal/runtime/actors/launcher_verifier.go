package actors

import (
	"errors"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream/transport"
)

// LauncherVerifier builds the production worker-identity check from the same
// exact WSS endpoint the guests dial. Neither a hello nor a forwarded header
// gets to choose the proof target or the broker's reader account.
func LauncherVerifier(st *store.Store, workerWSS, brokerURL, accountTokenFile string, httpClient *http.Client) (*cipherclient.LauncherVerifier, string, error) {
	if st == nil || accountTokenFile == "" {
		return nil, "", errors.New("launcher verification needs its owner store and daemon service identity")
	}
	if err := transport.ValidateAddress(workerWSS); err != nil {
		return nil, "", err
	}
	target := "https://" + strings.TrimPrefix(workerWSS, "wss://")
	v, err := cipherclient.NewLauncherVerifier(cipherclient.LauncherVerifierOptions{
		BrokerURL: brokerURL, Account: cipher.RegistrarIdentity{TokenFile: accountTokenFile},
		Origins: []string{strings.TrimSuffix(target, transport.Path)}, Replay: store.ActorLauncherProofs{Store: st},
		// The worker endpoint is private and every actor shares its project's
		// daemon bucket; a hello cannot spoof its own rate-limit partition.
		Address: func(*http.Request) string { return "actor-worker-stream" }, HTTP: httpClient,
	})
	return v, target, err
}
