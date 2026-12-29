package dpopprooftest

import (
	"crypto/ecdsa"
	"fmt"
	"net/http"
	"time"

	"authelia.com/provider/oauth2"
	"authelia.com/provider/oauth2/handler/rfc9449"
	"authelia.com/provider/oauth2/token/jose"
)

func TradeRefusal(proof, tokenURL string) (why string, signer *ecdsa.PublicKey) {
	parsed, err := rfc9449.ParseProof(proof, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		return oauth2.ErrorToRFC6749Error(err).HintField, nil
	}
	signer, _ = parsed.JWK.Key.(*ecdsa.PublicKey)
	switch {
	case parsed.Method != http.MethodPost || parsed.URL != tokenURL:
		return fmt.Sprintf("its htm %q and htu %q are not POST and %q", parsed.Method, parsed.URL, tokenURL), signer
	case time.Since(parsed.IssuedAt) > time.Minute || time.Until(parsed.IssuedAt) > time.Second:
		return fmt.Sprintf("its iat %s is not within the last minute", parsed.IssuedAt), signer
	}
	return "", signer
}
