package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	baseGraphFixture    = "accounts { A {} }"
	baseGraphDigest     = "4151d9fe00e96043d867971beb750a7614cba0fe7434335ed9aace71f2e67812"
	mutatedGraphFixture = "accounts { A {}, B {} }"
	mutatedGraphDigest  = "3ab0514b775ab507ddb622a010d661937f03f56e2aba3b297c3e05ba9f3b9a19"

	maxCLIEnvelopeBytes = 450 * 1024
)

var requiredBrokerRefusals = []string{
	"HEAD /v1/nats-hold",
	"GET /v1/nats-hold/records",
	"GET /v1/nats-hold/cutover",
	"PUT /v1/nats-hold",
	"POST /v1/nats-hold/restore",
	"PUT /v1/nats-hold/records",
	"DELETE /v1/nats-hold/records",
	"PUT /v1/nats-hold/cutover",
	"GET /v1/pending",
	"POST /v1/requests",
	"GET /v1/nats-hold (unlisted)",
	"GET /v1/nats-hold (wrong-audience)",
}

type pendingError struct{ reason string }

func (e *pendingError) Error() string { return e.reason }

type statusError struct {
	url    string
	status int
}

func (e *statusError) Error() string { return fmt.Sprintf("fetch %s: HTTP %d", e.url, e.status) }

func download(ctx context.Context, client *http.Client, url, dest string, maxBytes int64) error {
	err := fetch(ctx, client, url, dest, maxBytes, nil)
	var refused *statusError
	if errors.As(err, &refused) && refused.status == http.StatusNotFound {
		return &pendingError{url + " is not published yet (HTTP 404)"}
	}
	return err
}

func attestations(ctx context.Context, client *http.Client, url, dest string, maxBytes int64) error {
	return fetch(ctx, client, url, dest, maxBytes, http.Header{
		"Accept": {"application/vnd.github+json"}, "X-Github-Api-Version": {"2022-11-28"},
	})
}

func fetch(ctx context.Context, client *http.Client, url, dest string, maxBytes int64, header http.Header) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	maps.Copy(req.Header, header)
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("fetch %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if limited, end := rateLimit(resp); limited {
			return &pendingError{"GitHub refused " + url + " for its rate limit, which " + end}
		}
		return &statusError{url, resp.StatusCode}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return fmt.Errorf("read %s: %w", url, err)
	}
	if int64(len(data)) > maxBytes {
		return fmt.Errorf("%s exceeds %d bytes", url, maxBytes)
	}
	return os.WriteFile(dest, data, 0o600)
}

func rateLimit(resp *http.Response) (bool, string) {
	if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusTooManyRequests {
		return false, ""
	}
	if wait := resp.Header.Get("Retry-After"); wait != "" {
		seconds, err := strconv.Atoi(wait)
		answered, dateErr := http.ParseTime(resp.Header.Get("Date"))
		if err != nil || dateErr != nil {
			return true, "names no end"
		}
		return true, "ends at " + answered.Add(time.Duration(seconds)*time.Second).UTC().Format(time.RFC3339)
	}
	if resp.Header.Get("X-RateLimit-Remaining") != "0" {
		return false, ""
	}
	reset, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64)
	if err != nil {
		return true, "names no end"
	}
	return true, "ends at " + time.Unix(reset, 0).UTC().Format(time.RFC3339)
}

func checkArchiveChecksum(archive string, sums []byte) (string, error) {
	name := filepath.Base(archive)
	var listed []string
	for line := range strings.Lines(string(sums)) {
		fields := strings.Fields(line)
		if len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == name {
			listed = append(listed, fields[0])
		}
	}
	if len(listed) != 1 {
		return "", fmt.Errorf("SHA256SUMS has %d lines for %s, want 1", len(listed), name)
	}
	if !isLowerHex(listed[0], 64) {
		return "", fmt.Errorf("SHA256SUMS's line for %s holds no SHA-256", name)
	}
	data, err := os.ReadFile(archive)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	actual := hex.EncodeToString(sum[:])
	if actual != listed[0] {
		return "", fmt.Errorf("%s's SHA-256 is %s, and SHA256SUMS lists %s", name, actual, listed[0])
	}
	return actual, nil
}

func checkProvenance(verified []byte, identity, sourceDigest string) (string, error) {
	var entries []struct {
		VerificationResult struct {
			Signature struct {
				Certificate struct {
					SubjectAlternativeName string `json:"subjectAlternativeName"`
					SourceRepositoryURI    string `json:"sourceRepositoryURI"`
					SourceRepositoryRef    string `json:"sourceRepositoryRef"`
					SourceRepositoryDigest string `json:"sourceRepositoryDigest"`
					RunnerEnvironment      string `json:"runnerEnvironment"`
				} `json:"certificate"`
			} `json:"signature"`
		} `json:"verificationResult"`
	}
	if err := json.Unmarshal(verified, &entries); err != nil {
		return "", fmt.Errorf("read gh attestation verify output: %w", err)
	}
	if len(entries) == 0 {
		return "", errors.New("gh attestation verify verified no attestation")
	}
	for i, entry := range entries {
		cert := entry.VerificationResult.Signature.Certificate
		switch {
		case cert.SubjectAlternativeName != identity:
			return "", fmt.Errorf("attestation %d is signed by %q, not %q", i, cert.SubjectAlternativeName, identity)
		case cert.SourceRepositoryURI != "https://github.com/cybermonklabs/legion":
			return "", fmt.Errorf("attestation %d names repository %q", i, cert.SourceRepositoryURI)
		case cert.SourceRepositoryRef != "refs/heads/main":
			return "", fmt.Errorf("attestation %d names source ref %q, not refs/heads/main", i, cert.SourceRepositoryRef)
		case cert.RunnerEnvironment != "github-hosted":
			return "", fmt.Errorf("attestation %d ran on runner environment %q", i, cert.RunnerEnvironment)
		case !isLowerHex(cert.SourceRepositoryDigest, 40):
			return "", fmt.Errorf("attestation %d names source digest %q, not a full commit", i, cert.SourceRepositoryDigest)
		case sourceDigest != "" && cert.SourceRepositoryDigest != sourceDigest:
			return "", fmt.Errorf("attestation %d names source commit %s, not %s", i, cert.SourceRepositoryDigest, sourceDigest)
		}
		sourceDigest = cert.SourceRepositoryDigest
	}
	return sourceDigest, nil
}

func checkSchema(schema []byte, version string) error {
	var served struct {
		Name      string                     `json:"name"`
		Version   string                     `json:"version"`
		Functions map[string]json.RawMessage `json:"functions"`
		Resources map[string]struct {
			IsComponent bool `json:"isComponent"`
		} `json:"resources"`
	}
	if err := json.Unmarshal(schema, &served); err != nil {
		return fmt.Errorf("read the plugin's schema: %w", err)
	}
	if served.Name != "envoy-infra" || served.Version != version {
		return fmt.Errorf("the plugin serves %s %s, not envoy-infra %s", served.Name, served.Version, version)
	}
	for _, token := range []string{"envoy-infra:index:readLayoutStep", "envoy-infra:index:declaredGraphDigest"} {
		if _, ok := served.Functions[token]; !ok {
			return fmt.Errorf("the plugin's schema has no function %s", token)
		}
	}
	gate, ok := served.Resources["envoy-infra:index:CensusGate"]
	if !ok || gate.IsComponent {
		return errors.New("the plugin's schema has no custom resource envoy-infra:index:CensusGate")
	}
	return nil
}

func checkRefusedEnvelope(output []byte, runID, attempt, commit string) error {
	if len(output) > maxCLIEnvelopeBytes || bytes.Count(output, []byte("\n")) != 1 || !bytes.HasSuffix(output, []byte("\n")) {
		return errors.New("the command printed other than one JSON line")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(output, &fields); err != nil {
		return fmt.Errorf("the command's output is no JSON object: %w", err)
	}
	keys := slices.Sorted(maps.Keys(fields))
	if !slices.Equal(keys, []string{"attempt", "commit", "reading", "reason", "runId", "schemaVersion"}) {
		return fmt.Errorf("the command's envelope holds %v", keys)
	}
	var envelope struct {
		SchemaVersion int             `json:"schemaVersion"`
		RunID         string          `json:"runId"`
		Attempt       string          `json:"attempt"`
		Commit        string          `json:"commit"`
		Reading       json.RawMessage `json:"reading"`
		Reason        *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"reason"`
	}
	if err := json.Unmarshal(output, &envelope); err != nil {
		return err
	}
	switch {
	case envelope.SchemaVersion != 1:
		return fmt.Errorf("the envelope's schemaVersion is %d", envelope.SchemaVersion)
	case envelope.RunID != runID || envelope.Attempt != attempt || envelope.Commit != commit:
		return fmt.Errorf("the envelope names run %q attempt %q commit %q", envelope.RunID, envelope.Attempt, envelope.Commit)
	case string(envelope.Reading) != "null":
		return errors.New("the command claimed a reading for a refused read")
	case envelope.Reason == nil || envelope.Reason.Code != "layout_unreadable" || envelope.Reason.Message == "":
		return fmt.Errorf("the envelope's reason is %+v, not layout_unreadable", envelope.Reason)
	}
	return nil
}

type observations struct {
	Digest                string          `json:"digest"`
	MutatedDigest         string          `json:"mutatedDigest"`
	StepRefused           bool            `json:"stepRefused"`
	StepReadRequests      int             `json:"stepReadRequests"`
	StepLeakedSecret      bool            `json:"stepLeakedSecret"`
	PreviewSucceeded      bool            `json:"previewSucceeded"`
	PreviewHasGateCreate  bool            `json:"previewHasGateCreate"`
	PreviewJobs           int             `json:"previewJobs"`
	PreviewMints          int             `json:"previewMints"`
	PreviewHoldReads      int             `json:"previewHoldReads"`
	PreviewDeletes        int             `json:"previewDeletes"`
	PreviewRequests       int             `json:"previewRequests"`
	CLIExit               int             `json:"cliExit"`
	CLIEnvelopeProblem    string          `json:"cliEnvelopeProblem,omitempty"`
	CLIConfigMapRequests  int             `json:"cliConfigMapRequests"`
	CLIJobs               int             `json:"cliJobs"`
	BrokerStarted         bool            `json:"brokerStarted"`
	BrokerGETStatus       int             `json:"brokerGetStatus"`
	BrokerGETBody         json.RawMessage `json:"brokerGetBody"`
	BrokerOIDCDiscovery   int             `json:"brokerOidcDiscovery"`
	BrokerOIDCJWKS        int             `json:"brokerOidcJwks"`
	BrokerTablesUnchanged bool            `json:"brokerTablesUnchanged"`
	RefusedStatuses       map[string]int  `json:"refusedStatuses"`
}

func checkObservations(obs observations, digest string) error {
	var problems []error
	add := func(format string, args ...any) { problems = append(problems, fmt.Errorf(format, args...)) }
	if obs.Digest != digest {
		add("declaredGraphDigest answered %q for the reviewed graph, want %q", obs.Digest, digest)
	}
	if obs.MutatedDigest != mutatedGraphDigest || obs.MutatedDigest == obs.Digest {
		add("declaredGraphDigest answered %q for the mutated graph, want %q", obs.MutatedDigest, mutatedGraphDigest)
	}
	if !obs.StepRefused || obs.StepReadRequests < 1 {
		add("readLayoutStep refused=%t after %d refused ConfigMap reads, want a failed preview after at least one", obs.StepRefused, obs.StepReadRequests)
	}
	if obs.StepLeakedSecret {
		add("readLayoutStep's failure printed the kubeconfig's token")
	}
	if !obs.PreviewSucceeded || !obs.PreviewHasGateCreate {
		add("the CensusGate preview succeeded=%t and planned its create=%t", obs.PreviewSucceeded, obs.PreviewHasGateCreate)
	}
	if obs.PreviewJobs+obs.PreviewMints+obs.PreviewHoldReads+obs.PreviewDeletes+obs.PreviewRequests != 0 {
		add("the CensusGate preview made %d Jobs, %d mints, %d hold reads, %d deletes and %d fixture requests, want none",
			obs.PreviewJobs, obs.PreviewMints, obs.PreviewHoldReads, obs.PreviewDeletes, obs.PreviewRequests)
	}
	if obs.CLIExit != 0 || obs.CLIEnvelopeProblem != "" {
		add("census read exited %d with envelope problem %q, want exit 0 and layout_unreadable", obs.CLIExit, obs.CLIEnvelopeProblem)
	}
	if obs.CLIConfigMapRequests < 1 || obs.CLIJobs != 0 {
		add("census read made %d refused ConfigMap reads and %d Jobs, want at least one read and no Job", obs.CLIConfigMapRequests, obs.CLIJobs)
	}
	if !obs.BrokerStarted {
		add("envoy-broker did not start with BROKER_NATS_HOLD_READERS as its only Google caller")
	}
	var noRow struct {
		Error    string `json:"error"`
		HoldRead *bool  `json:"hold_read"`
	}
	if obs.BrokerGETStatus != http.StatusNotFound || json.Unmarshal(obs.BrokerGETBody, &noRow) != nil ||
		noRow.Error != "no_row" || noRow.HoldRead == nil || *noRow.HoldRead {
		add("the reader's GET /v1/nats-hold answered %d %s, want 404 no_row with hold_read false", obs.BrokerGETStatus, obs.BrokerGETBody)
	}
	if obs.BrokerOIDCDiscovery < 1 || obs.BrokerOIDCJWKS < 1 {
		add("the broker read the fixture issuer's discovery %d and keys %d times, want both", obs.BrokerOIDCDiscovery, obs.BrokerOIDCJWKS)
	}
	if !obs.BrokerTablesUnchanged {
		add("the reader's refused calls changed the hold tables")
	}
	for _, route := range requiredBrokerRefusals {
		switch status, ok := obs.RefusedStatuses[route]; {
		case !ok:
			add("no observation of %s", route)
		case status != http.StatusUnauthorized && status != http.StatusForbidden && status != http.StatusMethodNotAllowed:
			add("%s answered %d, want 401, 403 or 405", route, status)
		}
	}
	return errors.Join(problems...)
}

func isLowerHex(value string, length int) bool {
	if len(value) != length {
		return false
	}
	for _, c := range value {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
