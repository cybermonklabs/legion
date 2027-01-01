package oauth

import (
	"encoding/json"
	"io"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
)

func movePriorRegistration(annotation, legacyAccount string) *oauthwire.PriorRegistration {
	if annotation == "" || legacyAccount == "" {
		return nil
	}
	dec := json.NewDecoder(strings.NewReader(annotation))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return nil
	}
	var prior oauthwire.PriorRegistration
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil
		}
		switch key {
		case "principal":
			if prior.Principal != "" || dec.Decode(&prior.Principal) != nil || prior.Principal != "service:"+legacyAccount {
				return nil
			}
		case "key_thumbprint":
			if prior.KeyThumbprint != "" || dec.Decode(&prior.KeyThumbprint) != nil || prior.KeyThumbprint == "" {
				return nil
			}
		default:
			return nil
		}
	}
	if token, err := dec.Token(); err != nil || token != json.Delim('}') {
		return nil
	}
	if _, err := dec.Token(); err != io.EOF || prior.Principal == "" || prior.KeyThumbprint == "" {
		return nil
	}
	return &prior
}
