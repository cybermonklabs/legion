package main

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

// sealedToken seals a GitHub token as the server does: under a random nonce, bound to the token's kind
// and to its connection.
func sealedToken(t *testing.T, key, kind, owner, token string) string {
	t.Helper()
	block, err := aes.NewCipher([]byte(key))
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		t.Fatal(err)
	}
	return "gh1:" + base64.RawURLEncoding.EncodeToString(aead.Seal(nil, nil, []byte(token), []byte(kind+"\x00"+owner)))
}

// A connection's GitHub tokens are stored sealed under a random nonce, so the two sides' values differ
// whatever they hold. The run opens each with the worlds' key and compares the tokens: one of another
// connection or kind, or under another key, does not open, and differs.
func TestASealedTokenIsOpenedAndTheTokenItHoldsCompared(t *testing.T) {
	t.Parallel()
	const (
		owner             = "16:https://accounts8:alice-id:4242"
		baseMint, another = "ghu_16C7e42F292c6912E7710c838347Ae178B4a", "ghu_99C7e42F292c6912E7710c838347Ae178B4a"
		headMint          = "ghu_77C7e42F292c6912E7710c838347Ae178B4a"
	)
	key, other := strings.Repeat("k", 32), strings.Repeat("o", 32)
	seal := func(token string) string { return sealedToken(t, key, "access", owner, token) }
	stored := func(access any) []change {
		return []change{{Table: "github_connections", Op: "INSERT", New: row("issuer", "https://accounts", "subject", "alice-id", "github_user_id", json.Number("4242"),
			"access_token", access)}}
	}
	shapes := map[string]tableShape{"github_connections": {Name: "github_connections", Key: []string{"issuer", "subject"}}}
	const column = "table github_connections column access_token"
	for _, tc := range []struct {
		name        string
		left, right any
		want        []string
	}{
		{"one token, sealed twice", seal("a fixed token"), seal("a fixed token"), nil},
		{"another token under a valid seal", seal("a fixed token"), seal("a wrong token"), []string{column}},
		{"a token of another connection", seal("a fixed token"), sealedToken(t, key, "access", "16:https://accounts6:bob-id:4242", "a fixed token"), []string{column}},
		{"a refresh token in the access token's place", seal("a fixed token"), sealedToken(t, key, "refresh", owner, "a fixed token"), []string{column}},
		{"a token under another key", seal("a fixed token"), sealedToken(t, other, "access", owner, "a fixed token"), []string{column}},
		{"a token stored in the clear", seal("a fixed token"), "a fixed token", []string{column}},
		{"a token on one side alone", seal("a fixed token"), nil, []string{column}},
		{"two tokens neither of which opens", sealedToken(t, other, "access", owner, "a fixed token"), sealedToken(t, other, "access", owner, "a fixed token"), []string{column}},
		{"no token on either side", nil, nil, nil},
		{"a token each side's GitHub minted", seal(baseMint), seal(headMint), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := onePlainRequest()
			run.gitHubTokenKey = []byte(key)
			namedOnly(t, run.rows(0, shapes, stored(tc.left), stored(tc.right)), tc.want...)
		})
	}
	t.Run("a minted token that later names another", func(t *testing.T) {
		t.Parallel()
		run := onePlainRequest()
		run.gitHubTokenKey = []byte(key)
		namedOnly(t, run.rows(0, shapes, stored(seal(baseMint)), stored(seal(headMint))))
		namedOnly(t, run.rows(0, shapes, stored(seal(baseMint)), stored(seal(another))), column)
	})
}
