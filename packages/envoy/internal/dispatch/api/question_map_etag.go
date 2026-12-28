package api

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const QuestionMapETagKeyInfo = "dispatch question-map etag v1"

const (
	questionMapETagPrefix  = "qm3."
	questionMapETagMaxList = 8
	questionMapRoute       = "/api/v1/references/questions"
)

type questionMapCopyDoc struct {
	ID  string `json:"id"`
	Rev int64  `json:"r"`
}

type questionMapTagState struct {
	DocID           string               `json:"d"`
	DocRev          int64                `json:"dr"`
	OwnerIssueKey   string               `json:"oi,omitempty"`
	OwnerArtifactID string               `json:"oa,omitempty"`
	OwnerRev        int64                `json:"or,omitempty"`
	ProjectKey      string               `json:"p,omitempty"`
	ProjectRev      int64                `json:"pr,omitempty"`
	CopyDocs        []questionMapCopyDoc `json:"c,omitempty"`
	OwnQuestions    bool                 `json:"oq,omitempty"`
}

type questionMapValidator struct {
	sealed   *questionMapTagState
	hashBody bool
	sight    string
}

type questionMapETagSeal struct {
	aeads []cipher.AEAD
}

func newQuestionMapETagSeal(keys [][]byte) questionMapETagSeal {
	var seal questionMapETagSeal
	for _, key := range keys {
		block, err := aes.NewCipher(key)
		if err != nil {
			panic(fmt.Sprintf("dispatch: question-map ETag cipher: %v", err))
		}
		aead, err := cipher.NewGCMWithRandomNonce(block)
		if err != nil {
			panic(fmt.Sprintf("dispatch: question-map ETag AEAD: %v", err))
		}
		seal.aeads = append(seal.aeads, aead)
	}
	return seal
}

func (s questionMapETagSeal) ready() bool {
	return len(s.aeads) > 0
}

func (s questionMapETagSeal) seal(aad []byte, state questionMapTagState) (string, error) {
	if !s.ready() {
		return "", errors.New("question-map ETag seal has no key")
	}
	plain, err := json.Marshal(state)
	if err != nil {
		return "", err
	}
	ciphertext := s.aeads[0].Seal(nil, nil, plain, aad)
	return `"` + questionMapETagPrefix + base64.RawURLEncoding.EncodeToString(ciphertext) + `"`, nil
}

func (s questionMapETagSeal) openOpaque(aad []byte, opaque string) (questionMapTagState, error) {
	if !s.ready() {
		return questionMapTagState{}, errors.New("question-map ETag seal has no key")
	}
	encoded, ok := strings.CutPrefix(opaque, questionMapETagPrefix)
	if !ok {
		return questionMapTagState{}, fmt.Errorf("question-map ETag does not carry prefix %q", questionMapETagPrefix)
	}
	ciphertext, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return questionMapTagState{}, errors.New("question-map ETag is not base64url")
	}
	for _, aead := range s.aeads {
		plain, err := aead.Open(nil, nil, ciphertext, aad)
		if err != nil {
			continue
		}
		var state questionMapTagState
		if err := json.Unmarshal(plain, &state); err != nil {
			return questionMapTagState{}, errors.New("question-map ETag payload is malformed")
		}
		if state.OwnerIssueKey != "" && state.OwnerArtifactID != "" {
			return questionMapTagState{}, errors.New("question-map ETag names two owners")
		}
		return state, nil
	}
	return questionMapTagState{}, errors.New("question-map ETag does not open under any key for this request")
}

func (s *server) questionMapAAD(trees bool, kind, canonicalID string, who model.Actor, sight string) []byte {
	cred, _ := graphstore.ActingCredential(who).([]byte)
	return fmt.Appendf(nil,
		"trees=%t\nparser=%d\nbuild=%q\nroute=%q\nkind=%q\nid=%q\ncred=%q\nsight=%q\n",
		trees, pmdoc.DisplayTreeVersionNow(), s.deps.BuildCommit,
		questionMapRoute, kind, canonicalID, string(cred), sight,
	)
}

func questionMapSight(ctx context.Context) string {
	viewer, held := viewerFrom(ctx)
	if !held {
		return "unresolved"
	}
	digest := sha256.New()
	for _, project := range viewer.Sees {
		digest.Write([]byte(project))
		digest.Write([]byte{0})
	}
	_, _ = fmt.Fprintf(digest, "restricted=%t\nheld_to=%q\n", viewer.Restricted, viewer.HeldTo)
	return hex.EncodeToString(digest.Sum(nil))
}

func parseQuestionMapIfNoneMatch(headerValues []string) []string {
	var elements []string
	for _, line := range headerValues {
		elements = appendIfNoneMatchElements(elements, line)
		if len(elements) > questionMapETagMaxList {
			return nil
		}
	}
	var opaques []string
	for _, elem := range elements {
		if elem == "*" {
			continue
		}
		trimmed := strings.TrimPrefix(elem, "W/")
		if len(trimmed) < 2 || trimmed[0] != '"' || trimmed[len(trimmed)-1] != '"' {
			continue
		}
		opaque := trimmed[1 : len(trimmed)-1]
		if !strings.HasPrefix(opaque, questionMapETagPrefix) {
			continue
		}
		opaques = append(opaques, opaque)
	}
	return opaques
}

func appendIfNoneMatchElements(dst []string, line string) []string {
	start := 0
	inQuote := false
	for i := 0; i <= len(line); i++ {
		if i < len(line) {
			switch line[i] {
			case '"':
				inQuote = !inQuote
				continue
			case ',':
				if inQuote {
					continue
				}
			default:
				continue
			}
		}
		elem := strings.TrimSpace(line[start:i])
		start = i + 1
		if elem == "" {
			continue
		}
		dst = append(dst, elem)
		if len(dst) > questionMapETagMaxList {
			return dst
		}
	}
	return dst
}

type openedQuestionMapCandidate struct {
	quoted string
	state  questionMapTagState
}

func (s *server) checkQuestionMapNotModified(ctx context.Context, aad []byte, ifNoneMatch []string) (string, bool, error) {
	if !s.questionMapSeal.ready() || len(ifNoneMatch) == 0 {
		return "", false, nil
	}
	opaques := parseQuestionMapIfNoneMatch(ifNoneMatch)
	if len(opaques) == 0 {
		return "", false, nil
	}
	candidates := make([]openedQuestionMapCandidate, 0, len(opaques))
	for _, opaque := range opaques {
		state, err := s.questionMapSeal.openOpaque(aad, opaque)
		if err != nil {
			continue
		}
		candidates = append(candidates, openedQuestionMapCandidate{
			quoted: `"` + opaque + `"`,
			state:  state,
		})
	}
	if len(candidates) == 0 {
		return "", false, nil
	}

	docSet := map[string]struct{}{}
	ownerIssueSet := map[string]struct{}{}
	ownerArtifactSet := map[string]struct{}{}
	projectSet := map[string]struct{}{}
	for _, c := range candidates {
		if c.state.DocID != "" {
			docSet[c.state.DocID] = struct{}{}
		}
		for _, cd := range c.state.CopyDocs {
			if cd.ID != "" {
				docSet[cd.ID] = struct{}{}
			}
		}
		if c.state.OwnerIssueKey != "" {
			ownerIssueSet[c.state.OwnerIssueKey] = struct{}{}
		}
		if c.state.OwnerArtifactID != "" {
			ownerArtifactSet[c.state.OwnerArtifactID] = struct{}{}
		}
		if c.state.ProjectKey != "" {
			projectSet[c.state.ProjectKey] = struct{}{}
		}
	}

	revisions, err := refs.ReadQuestionMapRevisions(ctx, s.deps.Store.Pool, refs.QuestionMapRevisionKeys{
		Documents:      sortedMapKeys(docSet),
		OwnerIssues:    sortedMapKeys(ownerIssueSet),
		OwnerArtifacts: sortedMapKeys(ownerArtifactSet),
		Projects:       sortedMapKeys(projectSet),
	})
	if err != nil {
		return "", false, err
	}

	for _, c := range candidates {
		if !revisions.SeesEveryProject && !c.state.OwnQuestions {
			continue
		}
		if !candidateMatchesRevisions(c.state, revisions) {
			continue
		}
		if c.state.ProjectKey != "" {
			projects, err := s.requestViewer(ctx)
			if err != nil {
				return "", false, err
			}
			if !viewerReads(projects, c.state.ProjectKey) {
				continue
			}
		}
		return c.quoted, true, nil
	}
	return "", false, nil
}

func sortedMapKeys(set map[string]struct{}) []string {
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func candidateMatchesRevisions(state questionMapTagState, revisions refs.QuestionMapRevisions) bool {
	if revisions.Documents[state.DocID] != state.DocRev {
		return false
	}
	if state.OwnerIssueKey != "" && revisions.OwnerIssues[state.OwnerIssueKey] != state.OwnerRev {
		return false
	}
	if state.OwnerArtifactID != "" && revisions.OwnerArtifacts[state.OwnerArtifactID] != state.OwnerRev {
		return false
	}
	if state.ProjectKey != "" && revisions.Projects[state.ProjectKey] != state.ProjectRev {
		return false
	}
	for _, cd := range state.CopyDocs {
		if revisions.Documents[cd.ID] != cd.Rev {
			return false
		}
	}
	return true
}

func copySourceDocsToTag(docs []refs.CopySourceDoc) []questionMapCopyDoc {
	if len(docs) == 0 {
		return nil
	}
	out := make([]questionMapCopyDoc, len(docs))
	for i, d := range docs {
		out[i] = questionMapCopyDoc{ID: d.ArtifactID, Rev: d.Rev}
	}
	return out
}

type questionMapReadHooks struct {
	afterScope         func()
	beforeCopy         func()
	beforeCopySnapshot func()
}

func (s *server) writeBodyTaggedQuestionMap(w http.ResponseWriter, r *http.Request, kind string, answer referenceQuestions) {
	var encoded bytes.Buffer
	if err := json.NewEncoder(&encoded).Encode(answer); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("encode the question map: %w", err))
		return
	}
	setQuestionMapCacheHeaders(w, kind)
	body := encoded.Bytes()
	tagged := actorAnswer{ResponseWriter: w, request: r}
	if tagged.retagged(body) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(body); err != nil {
		slog.Warn("dispatch: write json failed", "error", err)
	}
}
