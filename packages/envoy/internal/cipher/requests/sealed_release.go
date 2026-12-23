package requests

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

var ErrSealedRelease = errors.New("a sealed release requires one proxied read-token profile and one repository target")

// checkSealedRelease runs before the mint. A sealed profile's ordinary release remains behind
// the proxy; the legacy github_app field may not release its token outside that proxy.
func checkSealedRelease(profile *policy.Profile, target record.Target, proxied bool, want releaseRead) error {
	sealed := profile != nil && profile.GitHub != nil && profile.GitHub.SealPublicKey != ""
	if sealed && (!proxied || want.narrowing != nil) {
		return ErrSealedRelease
	}
	if want.sealFor != nil && (!sealed || !proxied || want.narrowing != nil || target.Account == "" || len(target.Repositories) != 1) {
		return ErrSealedRelease
	}
	return nil
}

func sealGitHubRelease(block *policy.GitHubBlock, target record.Target, intent record.SealFor, token string, expires time.Time, clock time.Time, grantExpiry *time.Time) (string, error) {
	deadline := clock.Add(10 * time.Minute)
	if expires.Before(deadline) {
		deadline = expires
	}
	if grantExpiry != nil && grantExpiry.Before(deadline) {
		deadline = *grantExpiry
	}
	if deadline.Unix() <= clock.Unix() || token == "" {
		return "", fmt.Errorf("%w: the minted token has no remaining lifetime", ErrSealedRelease)
	}
	body, err := json.Marshal(struct {
		record.SealFor
		Repository string `json:"repository"`
		Expires    int64  `json:"expires"`
		Token      string `json:"token"`
	}{intent, target.Account + "/" + target.Repositories[0], deadline.Unix(), token})
	if err != nil {
		return "", err
	}
	return block.Seal(body)
}
