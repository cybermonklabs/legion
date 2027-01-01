package builder

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
)

const maxForgeResponse = 256 << 10

// SourceResolution records the GitHub repository binding observed before a direct checkout.
type SourceResolution struct {
	RepositoryID         int64  `json:"repositoryId"`
	ResolvedName         string `json:"resolvedName"`
	ResolvedRepositoryID int64  `json:"resolvedRepositoryId"`
	Commit               string `json:"commit"`
}

// ResolveSource reads the current GitHub name of the sealed repository ID before direct Git fetch.
// The commit is empty when the Job's branch fetch will decide the run's target; the resolution
// then binds the repository ID alone.
func ResolveSource(ctx context.Context, in SourceInputs) (SourceResolution, error) {
	if in.BundlePath != "" {
		return SourceResolution{}, errors.New("staged source bundles do not use GitHub source resolution")
	}
	repo, err := sourceRepositoryIdentity(in.Repo, in.RepositoryID)
	if err != nil {
		return SourceResolution{}, err
	}
	if in.Commit != "" && !commitID.MatchString(in.Commit) {
		return SourceResolution{}, errors.New("source resolution requires a full commit or none")
	}
	if err := validateBrokerProfile(in.BrokerProfile); err != nil {
		return SourceResolution{}, err
	}
	if in.BrokerURL == "" {
		return lookupSource(ctx, http.DefaultTransport, "", in.RepositoryID, in.Commit)
	}
	return resolveSourceWithBroker(ctx, in, repo)
}

func resolveSourceWithBroker(ctx context.Context, in SourceInputs, repo string) (SourceResolution, error) {
	self, err := os.Executable()
	if err != nil {
		return SourceResolution{}, errors.New("locate the codegraph-bases executable for the scoped source lookup")
	}
	private, err := os.MkdirTemp("", ".source-resolution-")
	if err != nil {
		return SourceResolution{}, fmt.Errorf("create source resolution directory: %w", err)
	}
	defer os.RemoveAll(private)

	child := []string{self, "build", "resolve-source", strconv.FormatInt(in.RepositoryID, 10)}
	if in.Commit != "" {
		child = append(child, in.Commit)
	}
	cmd, err := sourceBrokerCommand(ctx, in.BrokerURL, repo, private,
		"Resolve the requested repository ID for a CodeGraph base Job", builderProcessEnv(private), child...)
	if err != nil {
		return SourceResolution{}, err
	}
	cmd.Stderr = io.Discard
	body, err := cmd.Output()
	if ctx.Err() != nil {
		return SourceResolution{}, ctx.Err()
	}
	if err != nil {
		var failure sourceLookupFailure
		if json.Unmarshal(body, &failure) == nil && failure.Reason != "" {
			err = failure
		}
		return SourceResolution{}, fmt.Errorf("resolve source with scoped broker profile %s: %w", sourceBrokerProfile, err)
	}
	var resolution SourceResolution
	if err := json.Unmarshal(body, &resolution); err != nil {
		return SourceResolution{}, errors.New("scoped broker child returned malformed source resolution JSON")
	}
	if resolution.RepositoryID != in.RepositoryID || resolution.ResolvedRepositoryID != in.RepositoryID || resolution.Commit != in.Commit {
		return SourceResolution{}, errors.New("scoped broker child returned a different source binding")
	}
	if _, err := sourceRepository(resolution.ResolvedName); err != nil {
		return SourceResolution{}, errors.New("scoped broker child returned an invalid repository name")
	}
	return resolution, nil
}

// ResolveSourceInBroker runs the hidden lookup command in the broker's Airlock environment.
// An empty commit resolves the repository ID before the Job's branch fetch.
func ResolveSourceInBroker(ctx context.Context, id int64, commit string, out io.Writer) error {
	if id <= 0 || (commit != "" && !commitID.MatchString(commit)) {
		return errors.New("source lookup requires a positive repository ID and a full commit or none")
	}
	resolution, err := lookupSourceInAirlock(ctx, id, commit)
	enc := json.NewEncoder(out)
	if err != nil {
		var failure sourceLookupFailure
		if errors.As(err, &failure) {
			if writeErr := enc.Encode(failure); writeErr != nil {
				return errors.Join(err, errors.New("write source lookup error"))
			}
		}
		return err
	}
	return enc.Encode(resolution)
}

func lookupSourceInAirlock(ctx context.Context, id int64, commit string) (SourceResolution, error) {
	token := os.Getenv(sourceBrokerProfile)
	if !cipheraddr.WholePlaceholder(token, cipheraddr.PlaceholderPrefix) {
		return SourceResolution{}, sourceLookupFailure{Reason: "placeholder"}
	}
	proxy, err := url.Parse(os.Getenv("HTTPS_PROXY"))
	if err != nil || (proxy.Scheme != "http" && proxy.Scheme != "https") || proxy.Hostname() == "" {
		return SourceResolution{}, sourceLookupFailure{Reason: "proxy"}
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = http.ProxyURL(proxy)
	defer transport.CloseIdleConnections()
	return lookupSource(ctx, transport, token, id, commit)
}

func lookupSource(ctx context.Context, transport http.RoundTripper, token string, id int64, commit string) (SourceResolution, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+githubname.APIHost+"/repositories/"+strconv.FormatInt(id, 10), nil)
	if err != nil {
		return SourceResolution{}, errors.New("create GitHub source lookup request")
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := transport.RoundTrip(req)
	if err != nil {
		if ctx.Err() != nil {
			return SourceResolution{}, ctx.Err()
		}
		return SourceResolution{}, sourceLookupFailure{Reason: "transport"}
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return SourceResolution{}, sourceLookupFailure{Reason: "status", Status: response.StatusCode}
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxForgeResponse+1))
	if err != nil {
		return SourceResolution{}, sourceLookupFailure{Reason: "body"}
	}
	if len(body) > maxForgeResponse {
		return SourceResolution{}, sourceLookupFailure{Reason: "size"}
	}
	var answer struct {
		ID       int64  `json:"id"`
		FullName string `json:"full_name"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return SourceResolution{}, sourceLookupFailure{Reason: "json"}
	}
	if answer.ID != id {
		return SourceResolution{}, sourceLookupFailure{Reason: "id"}
	}
	name := "github.com/" + answer.FullName
	if _, err := sourceRepository(name); err != nil || (token != "" && strings.Contains(name, token)) {
		return SourceResolution{}, sourceLookupFailure{Reason: "name"}
	}
	return SourceResolution{RepositoryID: id, ResolvedName: name, ResolvedRepositoryID: answer.ID, Commit: commit}, nil
}

type sourceLookupFailure struct {
	Reason string `json:"reason"`
	Status int    `json:"status,omitempty"`
}

func (f sourceLookupFailure) Error() string {
	switch f.Reason {
	case "placeholder":
		return "scoped broker child requires an Airlock placeholder"
	case "proxy":
		return "scoped broker child requires an Airlock HTTPS_PROXY URL"
	case "transport":
		return "GitHub source lookup could not reach the API"
	case "status":
		if f.Status >= 300 && f.Status < 400 {
			return fmt.Sprintf("GitHub source lookup refused a redirect (HTTP %d)", f.Status)
		}
		return fmt.Sprintf("GitHub source lookup returned HTTP %d", f.Status)
	case "body":
		return "could not read the GitHub source response"
	case "size":
		return fmt.Sprintf("GitHub source response exceeds %d bytes", maxForgeResponse)
	case "json":
		return "GitHub source response contains malformed JSON"
	case "id":
		return "GitHub source response returned a different repository ID"
	case "name":
		return "GitHub source response contains an invalid full_name"
	default:
		return "GitHub source lookup failed"
	}
}
