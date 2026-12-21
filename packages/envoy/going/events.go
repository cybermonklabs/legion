// Package going answers a question from what Dispatch holds: it searches, shows the hits to a
// text model, and streams the model's answer to the reader as server-sent events. It sits outside
// internal/ so the daemon can speak the same stream, and it holds no store, no HTTP route and no
// model loop of its own: the frames of the stream, the hit they name, the answer call it makes
// through agentloop.Run, and the filter that clears the model's text before a reader sees a byte
// of it.
//
// Every name, code and bound of the stream comes from contracts, generated from
// packages/contracts, so the server that writes a frame and the page that reads it cannot drift
// apart; nothing here declares a second copy of one.
package going

import (
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// Event is one frame of an answer's stream. Data is one of the payload types below, and the
// stream's writer marshals it as the frame's data.
type Event struct {
	Name string
	Data any
}

// Terminal reports whether this event ends a stream: exactly one of end and error does, and a
// reader stops on either.
func (e Event) Terminal() bool {
	return e.Name == contracts.GoingEventEnd || e.Name == contracts.GoingEventError
}

// TextData carries the next piece of the answer, in the order the model wrote it. It is plain
// text: every ASCII punctuation byte in it is backslash-escaped, which closes markdown's own
// constructs, so nothing a renderer is given can become a link, an image, a tag or a code span,
// by itself or by two frames meeting; and a word GFM would link on its own, which no escape
// closes, is dropped rather than sent. The links of an answer are its ItemData frames and
// nothing else. A replace frame voids every text frame before it (Replace).
type TextData struct {
	Text string `json:"text"`
}

// ItemData names one thing the answer cites, so the reader's page can link it. Href is the
// cited hit's own href, and it is the one link the stream carries. Title, Kind and ID are plain
// text, which a reader is shown as text and never read as markdown.
type ItemData struct {
	Kind  string `json:"kind"`
	ID    string `json:"id"`
	Href  string `json:"href"`
	Title string `json:"title"`
}

// CutData says the answer was cut at contracts.GoingAnswerWordMax, with the words it kept.
type CutData struct {
	Words int `json:"words"`
}

// ChangedData says the server did not pass the model's answer on as the model wrote it, with how
// many pieces of it that came to: a link or image reduced to the text a reader sees of it, a
// dropped tag or autolink, and a word GFM would have linked on its own. A link to a hit the
// model was given is no such change: the item frame carries it.
type ChangedData struct {
	Dropped int `json:"dropped"`
}

// NoneData says the model produced no answer text at all. It carries no field, and is a type of
// its own so a none frame is written the same way as every other.
type NoneData struct{}

// ReplaceData says the answer the frames before it carried is void: the server's check refused
// it, or a model call of the run began its answer again after words an earlier, finished model
// call wrote (answerRun.beginAgain), which can happen more than once in a run. It carries no field,
// and is a type of its own so a replace frame is written the same way as every other.
type ReplaceData struct{}

// WaitData says the answer waits for the model service: the model service answered the run's
// model call with a 429, which the run waits out before it makes the call again. Until is the
// moment that wait ends, in RFC 3339 and UTC, while the run waits, and is left out once the wait
// ended.
type WaitData struct {
	Until string `json:"until,omitempty"`
}

// EndData ends a stream that answered, with what the answer came to.
type EndData struct {
	Words int `json:"words"`
	Items int `json:"items"`
}

// ErrorData ends a stream that failed, naming the failure by one of the contracts.GoingError
// codes alone: a model service's own words are never shown to a reader.
type ErrorData struct {
	Code string `json:"code"`
}

// Text is the next piece of the answer, escaped as TextData says.
func Text(text string) Event {
	return Event{Name: contracts.GoingEventText, Data: TextData{Text: text}}
}

// Item names a hit the answer cites, by the fields the page links and shows.
func Item(hit Hit) Event {
	return Event{Name: contracts.GoingEventItem, Data: ItemData{
		Kind:  hit.Kind,
		ID:    hit.ID,
		Href:  hit.Href,
		Title: hit.Title,
	}}
}

// Cut says the answer stopped at its word cap, after words words.
func Cut(words int) Event {
	return Event{Name: contracts.GoingEventCut, Data: CutData{Words: words}}
}

// Changed says the server did not pass the answer on as the model wrote it: a link or an image
// stands as the text a reader sees of it, and a tag or a word GFM would have linked is gone.
func Changed(dropped int) Event {
	return Event{Name: contracts.GoingEventChanged, Data: ChangedData{Dropped: dropped}}
}

// None says the model wrote no answer. An answer that kept no link is not none, and neither is
// one the server reduced or dropped every word of: each is shown with what it came to. Such an
// answer whose end counts 0 items rests on no source.
func None() Event {
	return Event{Name: contracts.GoingEventNone, Data: NoneData{}}
}

// Replace says the answer some of whose words had already streamed is void: the server's check
// refused it, or the model began its answer again after words a finished model call wrote. Every
// text, item, cut, changed and none frame before it is void, and the frames after it are the
// answer from its first word.
func Replace() Event {
	return Event{Name: contracts.GoingEventReplace, Data: ReplaceData{}}
}

// Wait says the run's model call waits for the model service up to the moment until, when its
// wait on a 429 ends, or, given the zero time, that the wait ended and the call is made again. It
// changes the meaning of no other frame.
func Wait(until time.Time) Event {
	var data WaitData
	if !until.IsZero() {
		data.Until = until.UTC().Format(time.RFC3339)
	}
	return Event{Name: contracts.GoingEventWait, Data: data}
}

// End ends a stream that answered.
func End(words, items int) Event {
	return Event{Name: contracts.GoingEventEnd, Data: EndData{Words: words, Items: items}}
}

// Fault ends a stream that failed. It is not named Error, because an Event is not an error.
func Fault(code string) Event {
	return Event{Name: contracts.GoingEventError, Data: ErrorData{Code: code}}
}

// Hit is one search hit as the answerer sees it: what the model may cite, and what the stream
// names when the answer links it. Snippet is search's own snippet of it, as plain text: the body a
// hit that names no block is given (Request.Bodies). Block is the block of the hit that search
// matched (SearchResult.BlockID), empty for none.
type Hit struct {
	Kind    string
	ID      string
	Title   string
	Href    string
	Snippet string
	Block   string
}

// Key names a hit across kinds, since an id is unique only within its kind.
func (h Hit) Key() string { return h.Kind + ":" + h.ID }
