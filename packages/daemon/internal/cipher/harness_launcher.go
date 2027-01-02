package cipher

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/redact"
)

var harnessLauncherClaim = regexp.MustCompile(`^[a-z][a-z0-9-]{0,127}$`)

// HarnessLauncherEnrollment is Cipher's verified identity and epoch for a launcher proof.
type HarnessLauncherEnrollment struct {
	Claim          string `json:"claim"`
	EnrollmentID   string `json:"enrollment_id"`
	PodUID         string `json:"pod_uid"`
	Issuer         string `json:"issuer"`
	ServiceAccount string `json:"service_account"`
	KeyThumbprint  string `json:"key_thumbprint"`
	Epoch          uint64 `json:"epoch"`
}

// HarnessLauncherProofURL names the one claim and connection nonce a launcher proof must cover. It is
// the configured broker URL without its trailing slashes, then the route, so it is byte for byte the
// target the launcher signs. The broker URL must have no path: the broker checks a proof against its
// own public URL, which has no path, followed by the request's path, so a target under a path prefix
// would never verify there.
func (c *Client) HarnessLauncherProofURL(claim, nonce string) (string, error) {
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(nonce)
	if !harnessLauncherClaim.MatchString(claim) || len(nonce) != 43 || err != nil || len(decoded) != 32 {
		return "", errors.New("invalid harness launcher claim or connection nonce")
	}
	broker := strings.TrimRight(c.URL, "/")
	base, err := url.Parse(broker)
	if err != nil || !base.IsAbs() || base.Scheme != "https" || base.Opaque != "" || base.Host == "" || base.Hostname() == "" ||
		base.User != nil || base.Path != "" || base.RawPath != "" || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" ||
		strings.ContainsAny(broker, "?#") {
		return "", errors.New("the harness launcher needs a configured HTTPS broker URL with no path")
	}
	return broker + "/v1/harness-enrollments/" + claim + "/" + nonce, nil
}

// VerifyHarnessLauncherEnrollment asks Cipher to verify a fresh enrollment proof using the daemon's own account.
// The request carries the daemon's ServiceAccount bearer and the relayed proof, and no body.
func (c *Client) VerifyHarnessLauncherEnrollment(ctx context.Context, claim, nonce, proof string) (HarnessLauncherEnrollment, error) {
	endpoint, err := c.HarnessLauncherProofURL(claim, nonce)
	if err != nil {
		return HarnessLauncherEnrollment{}, err
	}
	if proof == "" {
		return HarnessLauncherEnrollment{}, errors.New("the harness launcher sent no enrollment proof")
	}
	token, err := c.serviceToken()
	if err != nil {
		return HarnessLauncherEnrollment{}, fmt.Errorf("verify the harness launcher enrollment: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return HarnessLauncherEnrollment{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Proof", proof)
	client := *http.DefaultClient
	if c.HTTP != nil {
		client = *c.HTTP
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return HarnessLauncherEnrollment{}, fmt.Errorf("verify the harness launcher enrollment: %w", err)
	}
	defer resp.Body.Close()
	raw, cut, err := redact.ReadBounded(resp.Body, answerBytes)
	if err != nil {
		return HarnessLauncherEnrollment{}, fmt.Errorf("verify the harness launcher enrollment: read the answer: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return HarnessLauncherEnrollment{}, refusal(resp.StatusCode, raw, cut)
	}
	var result HarnessLauncherEnrollment
	if cut || json.Unmarshal(raw, &result) != nil || result.Claim != claim || result.EnrollmentID == "" ||
		result.PodUID == "" || result.Issuer == "" || result.ServiceAccount == "" || result.KeyThumbprint == "" ||
		result.Epoch == 0 || result.Epoch > math.MaxInt64 {
		return HarnessLauncherEnrollment{}, errors.New("the broker's verified harness enrollment is incomplete or names another claim")
	}
	return result, nil
}
