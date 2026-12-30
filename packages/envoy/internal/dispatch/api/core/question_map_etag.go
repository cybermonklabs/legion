package core

import (
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"

	"strings"
)

const (
	QuestionMapETagPrefix = "qm3."
)

type QuestionMapCopyDoc struct {
	ID  string `json:"id"`
	Rev int64  `json:"r"`
}

type QuestionMapTagState struct {
	DocID           string               `json:"d"`
	DocRev          int64                `json:"dr"`
	OwnerIssueKey   string               `json:"oi,omitempty"`
	OwnerArtifactID string               `json:"oa,omitempty"`
	OwnerRev        int64                `json:"or,omitempty"`
	ProjectKey      string               `json:"p,omitempty"`
	ProjectRev      int64                `json:"pr,omitempty"`
	CopyDocs        []QuestionMapCopyDoc `json:"c,omitempty"`
}

type QuestionMapETagSeal struct {
	Aeads []cipher.AEAD `json:"-" dispatch:"private"`
}

func (s QuestionMapETagSeal) Ready() bool {
	return len(s.Aeads) > 0
}

func (s QuestionMapETagSeal) Seal(aad []byte, state QuestionMapTagState) (string, error) {
	if !s.Ready() {
		return "", errors.New("question-map ETag seal has no key")
	}
	plain, err := json.Marshal(state)
	if err != nil {
		return "", err
	}
	ciphertext := s.Aeads[0].Seal(nil, nil, plain, aad)
	return `"` + QuestionMapETagPrefix + base64.RawURLEncoding.EncodeToString(ciphertext) + `"`, nil
}

func (s QuestionMapETagSeal) OpenOpaque(aad []byte, opaque string) (QuestionMapTagState, error) {
	if !s.Ready() {
		return QuestionMapTagState{}, errors.New("question-map ETag seal has no key")
	}
	encoded, ok := strings.CutPrefix(opaque, QuestionMapETagPrefix)
	if !ok {
		return QuestionMapTagState{}, fmt.Errorf("question-map ETag does not carry prefix %q", QuestionMapETagPrefix)
	}
	ciphertext, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return QuestionMapTagState{}, errors.New("question-map ETag is not base64url")
	}
	for _, aead := range s.Aeads {
		plain, err := aead.Open(nil, nil, ciphertext, aad)
		if err != nil {
			continue
		}
		var state QuestionMapTagState
		if err := json.Unmarshal(plain, &state); err != nil {
			return QuestionMapTagState{}, errors.New("question-map ETag payload is malformed")
		}
		if state.OwnerIssueKey != "" && state.OwnerArtifactID != "" {
			return QuestionMapTagState{}, errors.New("question-map ETag names two owners")
		}
		return state, nil
	}
	return QuestionMapTagState{}, errors.New("question-map ETag does not open under any key for this request")
}

type QuestionMapReadHooks struct {
	AfterScope         func() `json:"-" dispatch:"private"`
	BeforeCopy         func() `json:"-" dispatch:"private"`
	BeforeCopySnapshot func() `json:"-" dispatch:"private"`
}
