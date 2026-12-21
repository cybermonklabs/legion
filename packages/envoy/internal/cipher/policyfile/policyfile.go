// Package policyfile defines the JSON exchanged by Cipher's policy writers and readers.
package policyfile

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

const Format = "cipher-policy/1"

// File holds policy rows to put and keys to remove, or the rows exported at a revision.
type File struct {
	Format      string                    `json:"format"`
	Revision    string                    `json:"revision,omitempty"`
	Credentials []policyrev.CredentialRow `json:"credentials,omitempty"`
	Profiles    []policyrev.ProfileRow    `json:"profiles,omitempty"`
	Policies    []Policy                  `json:"policies,omitempty"`
	Remove      Remove                    `json:"remove,omitzero"`
}

// Policy leaves the effect and affected credentials to the write service to derive.
type Policy struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

type Remove struct {
	Credentials []string `json:"credentials,omitempty"`
	Profiles    []string `json:"profiles,omitempty"`
	Policies    []string `json:"policies,omitempty"`
}

type Submission struct {
	File
	Via string `json:"via"`
}

// Change is a proposal with the report on which the browser's decision must be based.
type Change struct {
	ID              uuid.UUID       `json:"id"`
	State           string          `json:"state"`
	Author          string          `json:"author,omitempty"`
	Via             string          `json:"via,omitempty"`
	BaseRevision    int64           `json:"base_revision,string"`
	CurrentRevision int64           `json:"current_revision,string,omitempty"`
	AppliedRevision int64           `json:"applied_revision,string,omitempty"`
	File            File            `json:"items,omitzero"`
	ReportHash      string          `json:"report_hash"`
	Report          json.RawMessage `json:"report"`
	ConfirmURL      string          `json:"confirm_url"`
	OwnersWaiting   []string        `json:"owners_waiting"`
	Approvals       []Approval      `json:"approvals,omitempty"`
}

type Approval struct {
	Owner    string    `json:"owner"`
	Approver string    `json:"approver"`
	At       time.Time `json:"at"`
}

// Decode reads an input or export file, without the API submission's via field.
func Decode(r io.Reader) (File, error) {
	var file File
	if err := decode(r, &file); err != nil {
		return File{}, err
	}
	if err := file.validate(); err != nil {
		return File{}, err
	}
	return file, nil
}

// DecodeSubmission reads the launcher API's input, which cannot claim to be a browser submission.
func DecodeSubmission(r io.Reader) (Submission, error) {
	var sub Submission
	if err := decode(r, &sub); err != nil {
		return Submission{}, err
	}
	if err := sub.File.validate(); err != nil {
		return Submission{}, err
	}
	if sub.Revision != "" {
		return Submission{}, errors.New("revision belongs only in an export")
	}
	switch sub.Via {
	case "api", "command", "file":
		return sub, nil
	default:
		return Submission{}, errors.New("via must be api, command, or file")
	}
}

func decode(r io.Reader, dst any) error {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("read policy file: %w", err)
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		return errors.New("policy file must contain exactly one JSON object")
	}
	return nil
}

func (f File) validate() error {
	if f.Format != Format {
		return fmt.Errorf("format must be %q", Format)
	}
	if f.Revision != "" {
		n, err := strconv.ParseInt(f.Revision, 10, 64)
		if err != nil || n < 1 || strconv.FormatInt(n, 10) != f.Revision {
			return errors.New("revision must be a positive decimal revision number")
		}
	}
	return nil
}

// IsGitHubAppPolicyTag reports whether the policy store, not the secret store, owns this tag.
func IsGitHubAppPolicyTag(name string) bool {
	switch name {
	case "owner", "tier", "requesters", "dispatch-project", "project-channels", "judge", "max-grant", "admin":
		return true
	default:
		return false
	}
}
