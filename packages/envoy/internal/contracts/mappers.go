package contracts

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// The declaration form of the GitHub mappers. A mapper maps the deliveries of one GitHub event, for
// the actions its declaration names, to the envelopes the receiver publishes or to the CI
// observations the CI store records. Each mapper is a file of its own, the name githubMapperFile
// gives its event and kind, and that file holds one declaration,
// `var _ = declareMapper(mapperDecl{...})`, whose fields are every fact the package knows of the
// mapper. So two changes that map two events touch no file in common, and two changes that map one
// event meet as one file added twice, which git refuses to merge, rather than as two files that
// merge cleanly and map the event twice. No shared switch or list names an event, and no init
// function registers a mapper. TestNoEventAndActionIsDeclaredTwice and
// TestEachMapperIsDeclaredInTheFileItsNameNames hold the declarations to the form, and
// TestEveryMappedEventAndActionHasAGolden and TestEveryTextEnvelopeCarriesAuthorAssociation hold
// each one to its recorded payloads.

// githubDelivery is one GitHub webhook delivery as a mapper reads it: the headers that name it, the
// body's bytes as GitHub signed them, the ids the receiver gives its envelopes and the settings a
// mapper reads. A mapper decodes Body itself, into a struct of the fields it reads, so no mapper
// takes a map[string]any.
type githubDelivery struct {
	// Event is the delivery's X-GitHub-Event.
	Event string
	// ID is the delivery's X-GitHub-Delivery, from which each envelope's dedupe key is built.
	ID string
	// Parsed is the event already decoded by the receiver; raw-body replay leaves it nil.
	Parsed GithubEvent
	// BaseOnly builds the single-envelope API without publication-only workflow filters.
	BaseOnly bool
	// Body is the delivery's body, the bytes its signature covers.
	Body []byte
	// EventID and TraceID are the ids every envelope of the delivery carries.
	EventID, TraceID string
	// MentionTrigger is the word that mentions the agents in a comment or a review; an envelope
	// mapper publishes a mention copy of an envelope whose text holds it.
	MentionTrigger string
	// VerdictAppID is the verdict App's id, which a CI observation mapper reads to leave out that
	// App's own check suites and runs.
	VerdictAppID string
	// Unattributed has a CI observation mapper map a delivery that names no pull request to one
	// observation with Number "", and one that names a pull request to none (GithubCIUnattributed).
	Unattributed bool
}

// githubMapper is the function a declaration maps a delivery with: an envelopeMapper or an
// observationMapper. Its method is unexported, so no type outside this package is one.
type githubMapper interface {
	// kind names what the mapper makes, as the inventory tests' lines name it.
	kind() string
}

// envelopeMapper maps a delivery to the envelopes the receiver publishes for it, in the order it
// publishes them (each mention copy ahead of the envelope it copies, as GithubEnvelopes orders
// them), and to none for a delivery that is published nowhere. An error says the body does not
// decode as the event's.
type envelopeMapper func(delivery githubDelivery) ([]Envelope, error)

func (envelopeMapper) kind() string { return "envelope" }

// observationMapper maps a delivery to the CI observations the CI store records for it, one for
// each pull request it names (as GithubCIObservations maps them), and to none for a delivery that
// records nothing. For a delivery with Unattributed set it maps one that names no pull request to
// one observation with Number "", and one that names a pull request to none (as
// GithubCIUnattributed maps them). An error says the body does not decode as the event's.
type observationMapper func(delivery githubDelivery) ([]CIObservation, error)

func (observationMapper) kind() string { return "CI observation" }

// githubActions is the actions of its event a declaration maps: the values of the body's action
// that theseActions names, or every action (everyAction).
type githubActions struct {
	every bool
	names []string
}

// theseActions is the actions names name, each as GitHub writes the body's action.
func theseActions(names ...string) githubActions {
	return githubActions{names: names}
}

// everyAction is every action of an event, whatever the body's action is, and a body with no
// action, as a push's is: the mapper decides from the rest of the body what it makes, as a check
// run of any action is a CI observation.
func everyAction() githubActions {
	return githubActions{every: true}
}

// githubText is the text from outside that a declaration's envelopes carry: the body of a
// comment, of a review, of an issue or of a pull request, or none. An envelope that carries such a
// text carries its author's author_association beside its author, so that a reader tells the words
// of a member of the repository from a stranger's.
type githubText int

const (
	// noText is an envelope that carries no such text, and every CI observation mapper.
	noText githubText = iota
	// commentText is the body of a comment: an issue's, a pull request's, or a review comment.
	commentText
	// reviewText is the body of a pull request's review.
	reviewText
	// issueText is the body of an issue.
	issueText
	// pullRequestText is the body of a pull request.
	pullRequestText
)

// mapperDecl is one mapper as the file that declares it states it.
type mapperDecl struct {
	// Event is GitHub's name of the event the mapper takes, a delivery's X-GitHub-Event.
	Event string
	// Actions is the actions of Event the mapper takes.
	Actions githubActions
	// Text is the text from outside that the mapper's envelopes carry.
	Text githubText
	// Map is the mapper: an envelopeMapper or an observationMapper.
	Map githubMapper
	// Decode is this event's typed decoder, shared by its envelope and observation mappers.
	Decode func([]byte) (GithubEvent, error)
	// Kinds are the topic tokens this mapper introduces.
	Kinds []string
}

// mapperRegistry is every mapper a mapper file declares, in the order the files were initialized.
// Nothing appends to it once the package is initialized.
var mapperRegistry []mapperDecl

var githubMappers = map[string][]mapperDecl{}

// declareMapper adds one mapper to mapperRegistry and answers it. Each mapper file calls it once,
// from a package-level declaration, `var _ = declareMapper(mapperDecl{...})`, and never from an
// init function: Go initializes every package-level variable before main or a test starts, so the
// registry is whole before any function of the package runs.
func declareMapper(d mapperDecl) mapperDecl {
	githubMappers[d.Event] = append(githubMappers[d.Event], d)
	GithubTopicKinds = append(GithubTopicKinds, d.Kinds...)
	slices.Sort(GithubTopicKinds)
	GithubTopicKinds = slices.Compact(GithubTopicKinds)
	mapperRegistry = append(mapperRegistry, d)
	return d
}

// githubEventName is the form of GitHub's event names: words of lower-case letters and digits, the
// first starting with a letter, joined by single underscores (pull_request_review_comment,
// projects_v2_item).
var githubEventName = regexp.MustCompile(`^[a-z][a-z0-9]*(_[a-z0-9]+)*$`)

// githubMapperFile is the name of the file that declares the mapper m of event:
//
//	github_<event>.go     an envelope mapper
//	github_<event>_ci.go  a CI observation mapper
//
// An event whose last word is ci is refused, since the name of its envelope mapper's file would be
// the name of another event's CI observation mapper's file, and so is one whose last word is test,
// since go build reads github_<event>.go as a test file then. No package file but a mapper's has a
// name that begins github_.
func githubMapperFile(event string, m githubMapper) (string, error) {
	if !githubEventName.MatchString(event) {
		return "", fmt.Errorf("the event %q is no GitHub event name: words of lower-case letters and digits joined by single underscores", event)
	}
	last := event[strings.LastIndexByte(event, '_')+1:]
	if last == "ci" || last == "test" {
		return "", fmt.Errorf("the event %q ends in the word %s, which a mapper file's name cannot end in", event, last)
	}
	switch m.(type) {
	case envelopeMapper:
		return "github_" + event + ".go", nil
	case observationMapper:
		return "github_" + event + "_ci.go", nil
	}
	return "", fmt.Errorf("the declaration of %s names no mapper: its Map is neither an envelopeMapper nor an observationMapper", event)
}
