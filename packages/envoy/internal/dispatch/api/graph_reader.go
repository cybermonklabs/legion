package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// requestReader is the credential a read of the graph answers for: the person at the browser,
// the session a broker-issued token proved, or the person a personal token belongs to, as the
// record stores an actor (model.Actor.Recorded). Every read that reaches the node and tuple
// store takes one, and a node reserved for its author answers to that author alone - to a
// reader who is anybody else, such a node is one the graph does not hold (refs' visibility
// registry).
//
// It is the caller the route's caller gate admitted (admittedCaller): every route that reads the
// graph states a rule that mounts the gate, and the four that state callerNone (the two route
// indexes and the two block schemas) read no graph. ok is false once admittedCaller has written
// its 500 for a request that carries no admitted caller.
func (s *server) requestReader(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	actor, _, ok := s.admittedCaller(w, r)
	if !ok {
		return model.Actor{}, false
	}
	return actor.Recorded(), true
}

// everyReader is who a read of the graph answers for when what it reads is kept or sent where
// many readers read it rather than answered to the one person whose request made it. It proves
// no author, so a node reserved for its author is never in what everyone reads, whoever's
// request wrote it. Each path that reads as it does so on purpose, because no single acting
// person is the reader there:
//
//   - an event's payload (commentEventPayload, and messageCorrectionEvent for a message's edit
//     and delete) is appended once and read by every subscriber of the event's topics and every
//     reader of the issue's event log;
//   - a delivery's frame (finishPendingMessageDelivery) is sent to the session it targets and
//     read again by every reader of the conversation, not by the person who wrote the message;
//   - the record of a comment thread a document projects (ProjectMark, through
//     projectThreadMark from reopenCommentAs, editCommentAs and deleteCommentAs, and from
//     commentActionAs and writeComment, which both versions' comment writes run) is written
//     into the document every reader of that document reads;
//   - a comment list (answerCommentList, and the pages of it /api/v2 answers,
//     listIssueCommentsV2 and listArtifactCommentsV2) is kept in listAnswers, and validated, under
//     its owner's content validator (commentListValidator), made of no reader, beside the
//     reader's sight (listAnswerKey): its rows are read alike for every reader, so its bytes are
//     a function of what those two name;
//   - the judgment of the form of The Spec (approvedSpecTexts) reads the approved documents under
//     a root alike for each person whose request or approval it judges, and a reopen keeps its
//     findings as the reason of a request that every reader of the issue reads.
var everyReader = model.Actor{}
