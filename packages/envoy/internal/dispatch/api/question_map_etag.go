package api

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// QuestionMapETagKeyInfo is the HKDF info string used to derive the AES-256-GCM keys that seal
// GET /api/v1/references/questions validators from DISPATCH_SIGNING_KEY.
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

// questionMapTagState is the plaintext sealed inside a question-map ETag: every key the map
// depends on together with its kept revision from the three question-map revision tables
// (question_document_revisions, question_owner_revisions, question_project_revisions), written
// whole and never a sum. The owner is an issue (OwnerIssueKey) or a document no issue owns
// (OwnerArtifactID), at most one of the two; a tag that names both opens to nothing.
type questionMapTagState struct {
	DocID           string               `json:"d"`
	DocRev          int64                `json:"dr"`
	OwnerIssueKey   string               `json:"oi,omitempty"`
	OwnerArtifactID string               `json:"oa,omitempty"`
	OwnerRev        int64                `json:"or,omitempty"`
	ProjectKey      string               `json:"p,omitempty"`
	ProjectRev      int64                `json:"pr,omitempty"`
	CopyDocs        []questionMapCopyDoc `json:"c,omitempty"`
}

// questionMapETagSeal seals question-map validators under the first derived AES-256 key and opens
// them under any key of the set (key rotation), with AES-256-GCM and a random nonce per seal.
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

// questionMapAAD binds a sealed question-map ETag to the three lines listETag closes every list
// validator with (trees variant, display parser version, build commit), the route, the source's
// kind and canonical id, and the acting credential that the map's visibility rule reads.
func (s *server) questionMapAAD(trees bool, kind, canonicalID string, who model.Actor) []byte {
	// ActingCredential answers nil or the proved author's JSON, which binds as it is written.
	cred, _ := graphstore.ActingCredential(who).([]byte)
	return fmt.Appendf(nil,
		"trees=%t\nparser=%d\nbuild=%q\nroute=%q\nkind=%q\nid=%q\ncred=%q\n",
		trees, pmdoc.DisplayTreeVersionNow(), s.deps.BuildCommit,
		questionMapRoute, kind, canonicalID, string(cred),
	)
}

// callerCredential names one caller among the viewers this process remembers
// (AnswerNames.rememberViewer): everything of the caller access.Resolve reads a viewer from - the
// acting credential, which names the person and the session, and then, in the order Resolve
// reads them, the credential's project list, whether a broker proved it and whether an agent acts
// for the person - so two credentials of one person that Resolve can read apart never share a
// slot. It is "" for a caller that proved none. who is the caller as optionalActor answers it, its
// credential included, at the store (resolveViewer) and at the lookup (questionMapSightAAD) alike:
// a recorded actor (model.Actor.Recorded) carries no credential, so it would read as one that lists
// no project and no broker proved, and a broker token, which always names its session, would never
// find its own slot.
func callerCredential(who model.Actor) string {
	credential, _ := graphstore.ActingCredential(who).([]byte)
	if credential == nil {
		return ""
	}
	var projects []string
	broker := false
	if who.Credential != nil {
		projects, broker = who.Credential.Projects, who.Credential.Session != ""
	}
	return fmt.Sprintf("%s\nprojects=%q\nbroker=%t\nagent=%t", credential, projects, broker, who.Kind != "user" || who.Act != nil)
}

// questionMapSightAAD is aad bound as well to what caller, the caller whose request r carries,
// sees, where that caller does not see every row: a tag then opens only for a caller that sees
// the projects it saw when the tag was sealed, so one whose access has changed since - a project
// it was added to or taken off, or a member kind written - is answered the map anew, held to what
// it sees now, rather than 304. A caller that sees every row binds nothing more, so its tags are
// sealed and opened as they were before this. caller is the actor optionalActor answers, its
// credential included, which is what the viewer was remembered under (callerCredential).
//
// The three revision stamps a tag names do not cover this: they move on a write to the document,
// its owner and its project's access rule, and a caller's own standing is none of those. A person
// narrowed to a restricted member moves no project's rule, and its tags would otherwise stand.
//
// It reads the viewer this process remembers of that caller (AnswerNames.rememberedViewer), which
// every write that can move it drops, so a conditional read of this route sends no statement of
// its own: the read that answered the tag resolved that caller already. Where this process
// remembers none - its first answer to that caller, or the first after such a write - the viewer
// is resolved here, which is one statement, and the answer after it is the cheap one again.
// Between a write's commit and its notification reaching this process the remembered viewer is
// the one before the write, and a tag sealed for it still opens; a viewer whose resolve a
// notification crossed is not kept (AnswerNames.rememberViewer), so that window is the whole of
// it.
//
// It answers r carrying the viewer it read: the remembered one on its context (viewerKey), else
// the request requestViewer answers, whose promise is now resolved. The 304's check of the
// document's project (checkQuestionMapNotModified, through callerReads) reads that request's
// context, so the tag's sight and that check read one viewer, and a warm conditional read sends
// no statement for either.
//
// A resolve that fails - this one, or the one a promise of the gate's made before it (viewerCell)
// - is answered here, and the route writes it as the server's error: a tag bound to a sight
// nobody has would open for no caller, and the read behind it would answer the rows of a viewer
// that sees nothing.
func (s *server) questionMapSightAAD(r *http.Request, caller model.Actor, aad []byte) (*http.Request, []byte, error) {
	viewer, held := s.deps.AnswerNames.rememberedViewer(callerCredential(caller))
	if held {
		r = r.WithContext(context.WithValue(r.Context(), viewerKey{}, viewer))
	} else {
		var resolved bool
		var err error
		r, viewer, resolved, err = s.requestViewer(r)
		switch {
		case err != nil:
			return r, nil, err
		case !resolved:
			// A caller whose viewer this process cannot read keys its tags apart from every
			// caller's whose it can, as a list answer of such a caller is kept apart.
			return r, fmt.Appendf(aad, "sight=%q\n", unresolvedAnswerSight), nil
		}
	}
	if viewerSeesEveryRow(viewer) {
		return r, aad, nil
	}
	return r, fmt.Appendf(aad, "sight=%q\n", viewerSightKey(viewer)), nil
}

// parseQuestionMapIfNoneMatch parses RFC 9110 §13.1.2 If-None-Match header values into candidate
// opaque entity tags (weak W/ prefix stripped, quotes stripped, qm3. prefix required). A list with
// more than questionMapETagMaxList (8) non-empty elements skips 304 and reads the map; `*` is read
// as no field.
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

// appendIfNoneMatchElements splits a single If-None-Match header value on commas outside double
// quotes, appending trimmed non-empty elements to dst and stopping early past questionMapETagMaxList.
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

// checkQuestionMapNotModified checks If-None-Match candidates against the three question-map
// revision tables in a single SQL statement. It returns the matched quoted ETag and true when any
// opened candidate's sealed revisions all equal the database's current revisions (missing key = 0)
// and caller, the request's credential, reads the project of the candidate's document now
// (callerReads): a document of a project the caller no longer reads matches no tag, so the read
// answers it as a document hidden from the caller, with no 304 that says it has not changed. On
// the question map ctx carries the viewer the tag's sight was bound under (questionMapSightAAD),
// and callerReads reads that one: a reader taken off the project is refused once this process has
// read the access change, within the window questionMapSightAAD documents, and the check sends no
// statement of its own.
func (s *server) checkQuestionMapNotModified(ctx context.Context, caller model.Actor, aad []byte, ifNoneMatch []string) (string, bool, error) {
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
		if !candidateMatchesRevisions(c.state, revisions) {
			continue
		}
		if c.state.ProjectKey != "" {
			reads, err := s.callerReads(ctx, caller, c.state.ProjectKey)
			if err != nil {
				return "", false, err
			}
			if !reads {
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

// candidateMatchesRevisions is whether every revision state sealed is the one revisions holds of
// its key, a key revisions does not hold being at revision 0.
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

// questionMapReadHooks holds test-only synchronization callbacks inside readSourceQuestionMap.
type questionMapReadHooks struct {
	afterScope         func()
	beforeCopy         func()
	beforeCopySnapshot func()
}
