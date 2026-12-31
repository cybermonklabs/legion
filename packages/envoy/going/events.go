package going

import (
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type Event struct {
	Name string
	Data any
}

func (e Event) Terminal() bool {
	return e.Name == contracts.GoingEventEnd || e.Name == contracts.GoingEventError
}

type TextData struct {
	Text string `json:"text"`
}

type ItemData struct {
	Kind  string            `json:"kind"`
	ID    string            `json:"id"`
	Href  string            `json:"href"`
	Title string            `json:"title"`
	Owner model.SearchOwner `json:"owner,omitzero"`
}

type CutData struct {
	Words int `json:"words"`
}

type ChangedData struct {
	Dropped int `json:"dropped"`
}

type NoneData struct{}

type ReplaceData struct{}

type WaitData struct {
	Until string `json:"until,omitempty"`
}

type EndData struct {
	Words int `json:"words"`
	Items int `json:"items"`
}

type ErrorData struct {
	Code string `json:"code"`
}

func Text(text string) Event {
	return Event{Name: contracts.GoingEventText, Data: TextData{Text: text}}
}

func Item(hit Hit) Event {
	return Event{Name: contracts.GoingEventItem, Data: ItemData{
		Kind:  hit.Kind,
		ID:    hit.ID,
		Href:  hit.Href,
		Title: hit.Title,
		Owner: hit.Owner,
	}}
}

func Cut(words int) Event {
	return Event{Name: contracts.GoingEventCut, Data: CutData{Words: words}}
}

func Changed(dropped int) Event {
	return Event{Name: contracts.GoingEventChanged, Data: ChangedData{Dropped: dropped}}
}

func None() Event {
	return Event{Name: contracts.GoingEventNone, Data: NoneData{}}
}

func Replace() Event {
	return Event{Name: contracts.GoingEventReplace, Data: ReplaceData{}}
}

func Wait(until time.Time) Event {
	var data WaitData
	if !until.IsZero() {
		data.Until = until.UTC().Format(time.RFC3339)
	}
	return Event{Name: contracts.GoingEventWait, Data: data}
}

func End(words, items int) Event {
	return Event{Name: contracts.GoingEventEnd, Data: EndData{Words: words, Items: items}}
}

func Fault(code string) Event {
	return Event{Name: contracts.GoingEventError, Data: ErrorData{Code: code}}
}

type Hit struct {
	Kind    string
	ID      string
	Title   string
	Href    string
	Snippet string
	Block   string
	Owner   model.SearchOwner
	// Lead marks the issue of the person's page or an issue the words name: its body also holds
	// its oldest open asks and its sub-issues.
	Lead bool
}

func (h Hit) Key() string { return h.Kind + ":" + h.ID }
