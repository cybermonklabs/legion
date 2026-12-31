package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
)

// The merge-bot session's record is an uploaded JSON file on a Dispatch issue. The merge train's
// session writes it, with one train_merges entry per UTC day. A run names it with --record-issue
// and --record-artifact, whose defaults name the record of INFRA-7964.
const (
	defaultRecordIssue    = "INFRA-7964"
	defaultRecordArtifact = "merge-bot-record-json"
	sessionRecordHelp     = `The merge-bot session's record: the merge train's session writes it as an uploaded JSON file on Dispatch, artifact --record-artifact (default ` + defaultRecordArtifact + `) of issue --record-issue (default ` + defaultRecordIssue + `), with one train_merges entry per UTC day. A run reads its newest version, as dispatch doc-read does: GET /api/v1/issues/<issue> for the artifact's newest version and its SHA-256, then GET /api/v1/artifacts/<id>/versions/<n> for its bytes, with DISPATCH_URL and DISPATCH_TOKEN. --record saves the version, the SHA-256 of the bytes and the JSON read, so --from-file judges the same record. No such artifact, bytes that differ from the listed SHA-256, JSON that cannot be read, a key outside the shape, an unset DISPATCH_URL or a refused read is UNKNOWN naming the issue and the artifact. --session FILE, a test override, is read in place of the artifact.`
)

// sessionRecord is the merge-bot session's record as writer reads it: the times of the merge
// train's merges for each UTC day, YYYY-MM-DD, from the train's own log, kept as the record gives
// them. writer judges them, and reads a day that is not a list of times as unreadable.
type sessionRecord struct {
	closedObject
	TrainMerges map[string]json.RawMessage `json:"train_merges,omitempty"`
}

func readSessionFile(path string) (sessionRecord, error) {
	source := "the merge-bot session's record " + path
	b, err := os.ReadFile(path)
	if err != nil {
		return sessionRecord{}, fmt.Errorf("%s is unreadable: %v", source, err)
	}
	session, g := decodeStrict[sessionRecord](source, b, true)
	if len(g) != 0 {
		return sessionRecord{}, buildReadError(g)
	}
	return session, nil
}

// sessionRecordSource names what a run read as the merge-bot session's record: a version of a
// Dispatch artifact, or the file --session named.
type sessionRecordSource struct {
	Issue    string `json:"issue,omitempty"`
	Artifact string `json:"artifact,omitempty"`
	Version  int    `json:"version,omitempty"`
	SHA256   string `json:"sha256,omitempty"`
	File     string `json:"file,omitempty"`
}

func sessionRecordFlags(fs *flag.FlagSet, o *options) {
	fs.StringVar(&o.recordIssue, "record-issue", defaultRecordIssue, "the Dispatch issue that holds the merge-bot session's record")
	fs.StringVar(&o.recordArtifact, "record-artifact", defaultRecordArtifact, "the slug of the merge-bot session's record, an uploaded JSON file on --record-issue")
	fs.StringVar(&o.session, "session", "", "a test override: a JSON file read as the merge-bot session's record in place of the Dispatch artifact")
}

func validSessionRecordArgs(o *options) error {
	switch {
	case strings.TrimSpace(o.recordIssue) == "":
		return errors.New("--record-issue must name a Dispatch issue")
	case strings.TrimSpace(o.recordArtifact) == "":
		return errors.New("--record-artifact must name the slug of a Dispatch artifact")
	}
	return nil
}

// readSessionRecord reads the merge-bot session's record: the file --session names, or else the
// newest version of artifact --record-artifact of issue --record-issue.
func (c *apiClient) readSessionRecord(ctx context.Context, o options) (sessionRecord, sessionRecordSource, error) {
	if o.session != "" {
		session, err := readSessionFile(o.session)
		return session, sessionRecordSource{File: o.session}, err
	}
	issue, slug := o.recordIssue, o.recordArtifact
	what := fmt.Sprintf("the merge-bot session's record, artifact %s of %s", slug, issue)
	if c.dispatch == "" {
		return sessionRecord{}, sessionRecordSource{}, fmt.Errorf("DISPATCH_URL is unset, so %s, was not read", what)
	}
	var listed struct {
		Artifacts []struct {
			ID       string `json:"id"`
			Slug     string `json:"slug"`
			Versions []struct {
				Number int    `json:"number"`
				SHA256 string `json:"sha256"`
			} `json:"versions"`
		} `json:"artifacts"`
	}
	err := c.dispatchAnswer(ctx, "/api/v1/issues/"+url.PathEscape(issue), "issue "+issue, url.Values{}, func(body io.Reader) error {
		if err := json.NewDecoder(io.LimitReader(body, inputLimit)).Decode(&listed); err != nil {
			return fmt.Errorf("the answer for issue %s is not JSON", issue)
		}
		return nil
	})
	if err != nil {
		return sessionRecord{}, sessionRecordSource{}, fmt.Errorf("%s, was not read: %w", what, err)
	}
	id, version, listedSHA := "", 0, ""
	for _, artifact := range listed.Artifacts {
		if artifact.Slug != slug {
			continue
		}
		id = artifact.ID
		for _, v := range artifact.Versions {
			if v.Number > version {
				version, listedSHA = v.Number, v.SHA256
			}
		}
	}
	switch {
	case id == "":
		return sessionRecord{}, sessionRecordSource{}, fmt.Errorf("issue %s holds no artifact %s, the merge-bot session's record", issue, slug)
	case version == 0:
		return sessionRecord{}, sessionRecordSource{}, fmt.Errorf("%s has no version", what)
	}
	var raw []byte
	name := fmt.Sprintf("artifact %s version %d", slug, version)
	err = c.dispatchAnswer(ctx, fmt.Sprintf("/api/v1/artifacts/%s/versions/%d", url.PathEscape(id), version), name, url.Values{}, func(body io.Reader) error {
		b, err := io.ReadAll(io.LimitReader(body, inputLimit+1))
		if err != nil || len(b) > inputLimit {
			return fmt.Errorf("the bytes of %s are unreadable", name)
		}
		raw = b
		return nil
	})
	if err != nil {
		return sessionRecord{}, sessionRecordSource{}, fmt.Errorf("%s, was not read: %w", what, err)
	}
	source := fmt.Sprintf("%s version %d", what, version)
	sum := sha256.Sum256(raw)
	digest := hex.EncodeToString(sum[:])
	if listedSHA != "" && digest != listedSHA {
		return sessionRecord{}, sessionRecordSource{}, fmt.Errorf("%s has SHA-256 %s, not %s as Dispatch lists it", source, digest, listedSHA)
	}
	session, g := decodeStrict[sessionRecord](source, raw, true)
	if len(g) != 0 {
		return sessionRecord{}, sessionRecordSource{}, buildReadError(g)
	}
	return session, sessionRecordSource{Issue: issue, Artifact: slug, Version: version, SHA256: digest}, nil
}
