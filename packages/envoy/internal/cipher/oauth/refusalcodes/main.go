// Command refusalcodes prints the OAuth error codes of the library errors the broker answers with,
// sorted, as the JSON list in the oauth package's testdata/refusal-codes.json.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"

	"authelia.com/provider/oauth2"
)

func main() {
	var codes []string
	for _, refusal := range []*oauth2.RFC6749Error{
		oauth2.ErrInvalidRequest,
		oauth2.ErrInvalidClient,
		oauth2.ErrInvalidGrant,
		oauth2.ErrUnauthorizedClient,
		oauth2.ErrUnsupportedGrantType,
		oauth2.ErrInvalidScope,
		oauth2.ErrAccessDenied,
		oauth2.ErrServerError,
		oauth2.ErrTemporarilyUnavailable,
		oauth2.ErrInvalidTarget,
		oauth2.ErrInvalidDPoPProof,
		oauth2.ErrUseDPoPNonce,
	} {
		codes = append(codes, refusal.ErrorField)
	}
	slices.Sort(codes)
	encoded, err := json.MarshalIndent(codes, "", "  ")
	if err == nil {
		_, err = os.Stdout.Write(append(encoded, '\n'))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "refusalcodes:", err)
		os.Exit(1)
	}
}
