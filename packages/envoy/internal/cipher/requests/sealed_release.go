package requests

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

var ErrSealedRelease = errors.New("a sealed release requires valid seal intent, one proxied read-token profile and one repository target")

// checkSealedRelease runs before the mint. A sealed profile never releases through the proxy
// or the legacy github_app field.
func checkSealedRelease(profile *policy.Profile, target record.Target, proxied bool, want releaseRead) error {
	sealed := profile != nil && profile.GitHub != nil && profile.GitHub.SealPublicKey != ""
	if sealed && want.sealFor == nil {
		return ErrSealedRelease
	}
	if want.sealFor != nil && (!sealed || !want.sealFor.Valid() || !proxied || want.airlockOnly || want.narrowing != nil ||
		target.Account == "" || len(target.Repositories) != 1 || target.Repositories[0] == "") {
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
