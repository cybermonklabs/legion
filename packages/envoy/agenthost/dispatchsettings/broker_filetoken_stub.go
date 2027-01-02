package dispatchsettings

import (
	"context"
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

type tokenFileReader struct {
	key     *dpopKey
	session string
}

func tokenFileClient(env Env, own string, read *readTrade, held *hookkit.Held) (*tokenFileReader, error) {
	return nil, errors.New("the token-file identity is not ported yet")
}

func (t *tokenFileReader) token(ctx context.Context) (string, error) {
	return "", errors.New("the token-file identity is not ported yet")
}

type fileTokenCredential struct {
	tokenFile   string
	keyFile     string
	url         string
	proofOrigin string
}

func (f fileTokenCredential) Headers(ctx context.Context, method, url, session string) (http.Header, error) {
	return nil, errors.New("the token-file credential is not ported yet")
}
