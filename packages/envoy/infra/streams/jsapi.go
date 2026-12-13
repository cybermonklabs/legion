package streams

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/streamset"
)

// RequestWait bounds each JetStream API request the streams commands and the writer hold send. A
// server that does not answer within it is UNKNOWN to the step that asked.
const RequestWait = 10 * time.Second

// Request sends body, JSON-encoded (an empty body when nil), on the JetStream API subject subject on
// conn, within RequestWait, and reads the answer into into (decodeAnswer). A request that draws no
// answer within RequestWait is its error, naming the subject.
func Request(ctx context.Context, conn *nats.Conn, subject string, body, into any) error {
	var raw []byte
	if body != nil {
		var err error
		if raw, err = json.Marshal(body); err != nil {
			return fmt.Errorf("encode the request to %s: %w", subject, err)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, RequestWait)
	defer cancel()
	answer, err := conn.RequestWithContext(ctx, subject, raw)
	if err != nil {
		return fmt.Errorf("request %s: %w", subject, err)
	}
	return decodeAnswer(subject, answer.Data, into)
}

// decodeAnswer reads raw, an answer to the JetStream API request on subject: the error the answer
// carries, a *jetstream.APIError wrapped with the subject, so a caller reads its err_code with
// errors.As; else the answer decoded into into, nothing for a nil into. A body that does not decode
// is its error.
func decodeAnswer(subject string, raw []byte, into any) error {
	var carried struct {
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(raw, &carried); err != nil {
		return fmt.Errorf("%s answered a body that does not decode: %w", subject, err)
	}
	if carried.Error != nil {
		return fmt.Errorf("%s: %w", subject, carried.Error)
	}
	if into == nil {
		return nil
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return fmt.Errorf("%s answered a body that does not decode: %w", subject, err)
	}
	return nil
}

// streamInfoSubject is the STREAM.INFO subject of stream name.
func streamInfoSubject(name string) string { return "$JS.API.STREAM.INFO." + name }

// StreamInfo is stream name's info on conn: one STREAM.INFO with no body, within RequestWait, so it
// never asks for the stream's stored subjects (subjects_filter), where a private issue key appears
// on ENVOY_NOTIFICATIONS. found is false for `stream not found` (err_code 10059) alone; any other
// error answer, an answer that does not decode, one for another stream, and no answer within
// RequestWait, is the error. Its answer is read as DecodeStreamInfo reads one.
func StreamInfo(ctx context.Context, conn *nats.Conn, name string) (streamset.Info, bool, error) {
	var info streamset.Info
	return streamInfoAnswer(name, &info, Request(ctx, conn, streamInfoSubject(name), nil, &info))
}

// DecodeStreamInfo reads raw, one answer to stream name's STREAM.INFO, as StreamInfo reads it: a
// reader of every reply to one request (the writer hold's, of a leaderless group's members) reads
// each through it.
func DecodeStreamInfo(name string, raw []byte) (streamset.Info, bool, error) {
	var info streamset.Info
	return streamInfoAnswer(name, &info, decodeAnswer(streamInfoSubject(name), raw, &info))
}

// streamInfoAnswer is one STREAM.INFO answer of stream name, which decoded into info with err:
// absent for err_code 10059, err for any other error, and an error for the info of another stream.
func streamInfoAnswer(name string, info *streamset.Info, err error) (streamset.Info, bool, error) {
	var refused *jetstream.APIError
	switch {
	case errors.As(err, &refused) && refused.ErrorCode == jetstream.JSErrCodeStreamNotFound:
		return streamset.Info{}, false, nil
	case err != nil:
		return streamset.Info{}, false, err
	case info.Config.Name != name:
		return streamset.Info{}, false, fmt.Errorf("STREAM.INFO of %s answered for stream %q", name, info.Config.Name)
	}
	return *info, true, nil
}

// The paged JetStream lists, by their subjects.
const (
	streamListSubject   = "$JS.API.STREAM.LIST"
	streamNamesSubject  = "$JS.API.STREAM.NAMES"
	consumerListSubject = "$JS.API.CONSUMER.LIST."
)

// listPage is one page of a paged JetStream list answer: STREAM.LIST's and STREAM.NAMES's entries
// are under `streams`, CONSUMER.LIST's under `consumers` (nats-server jetstream_api.go's
// JSApiStreamListResponse, JSApiStreamNamesResponse and JSApiConsumerListResponse), beside the
// names the server could not read (`missing`) and the streams it cannot run (`offline`).
type listPage[T any] struct {
	Total     int               `json:"total"`
	Offset    int               `json:"offset"`
	Limit     int               `json:"limit"`
	Missing   []string          `json:"missing,omitempty"`
	Offline   map[string]string `json:"offline,omitempty"`
	Streams   []T               `json:"streams"`
	Consumers []T               `json:"consumers"`
}

// pageRequest is the request of one page: the entries from offset on.
type pageRequest struct {
	Offset int `json:"offset"`
}

// listAll reads every page of the paged list at subject on conn, each page's entries read by
// entries and each named by key, and returns the entries once the entries and missing names
// listed reach the answer's total. Each page is asked at the count listed so far, so an entry
// deleted between two pages shifts the offsets: the next page skips one and answers a smaller
// total, which the entries listed still match, and an entry created between them can be listed
// again. Any answer that is not the whole list is its error, naming the subject: a request that
// draws no answer or an error, a page that does not decode, a `missing` list (clustered
// CONSUMER.LIST answers success with one for a consumer it could not read,
// jetstream_cluster.go:12003-12180), an `offline` list, an offset other than the one asked for, a
// total that changes between pages, an entry listed twice, more entries than the total, and a page
// that adds no entry before the total is reached. The one exception is a `missing` list that
// accept answers nil for (a nil accept accepts none, and accept's own error is returned as it is):
// its names are returned beside the entries and count toward the total and the next page's
// offset, since the server counts them so (STREAM.LIST's total is its stream assignments,
// jetstream_cluster.go:11994), and a name listed as an entry too is an error.
func listAll[T any](ctx context.Context, conn *nats.Conn, subject string, entries func(*listPage[T]) []T, key func(T) string, accept func(context.Context, []string) error) ([]T, []string, error) {
	var all []T
	var missing []string
	seen := map[string]bool{}
	total := -1
	for {
		offset := len(all) + len(missing)
		var page listPage[T]
		if err := Request(ctx, conn, subject, pageRequest{Offset: offset}, &page); err != nil {
			return nil, nil, fmt.Errorf("%s at offset %d: %w", subject, offset, err)
		}
		if len(page.Missing) > 0 {
			if accept == nil {
				return nil, nil, fmt.Errorf("%s at offset %d answered missing %v: the list is not complete", subject, offset, page.Missing)
			}
			if err := accept(ctx, page.Missing); err != nil {
				return nil, nil, err
			}
		}
		switch {
		case len(page.Offline) > 0:
			return nil, nil, fmt.Errorf("%s at offset %d answered offline %v: the list is not complete", subject, offset, page.Offline)
		case page.Offset != offset:
			return nil, nil, fmt.Errorf("%s answered offset %d to a request at offset %d", subject, page.Offset, offset)
		case total >= 0 && page.Total != total:
			return nil, nil, fmt.Errorf("%s's total changed from %d to %d between pages", subject, total, page.Total)
		}
		total = page.Total
		added := entries(&page)
		for _, entry := range added {
			name := key(entry)
			if seen[name] {
				return nil, nil, fmt.Errorf("%s listed %q twice", subject, name)
			}
			seen[name] = true
			all = append(all, entry)
		}
		for _, name := range page.Missing {
			if seen[name] {
				return nil, nil, fmt.Errorf("%s listed %q twice", subject, name)
			}
			seen[name] = true
			missing = append(missing, name)
		}
		switch counted := len(all) + len(missing); {
		case counted == total:
			return all, missing, nil
		case counted > total:
			return nil, nil, fmt.Errorf("%s listed %d entries of a total of %d", subject, counted, total)
		case len(added) == 0 && len(page.Missing) == 0:
			return nil, nil, fmt.Errorf("%s at offset %d added no entry, with %d of a total of %d listed: the list is not complete", subject, offset, counted, total)
		}
	}
}

// ListStreams is every stream of the account on conn with its info, from STREAM.LIST, page by
// page (listAll's rules), and the names a page answered `missing` that accept accepted (nil
// accepts none), checked against STREAM.NAMES (ListStreamNames): the two are answered from the
// same stream assignments, so a stream one holds and the other does not is the error, naming each.
// The streams census and the writer hold's census both read the account through it.
func ListStreams(ctx context.Context, conn *nats.Conn, accept func(context.Context, []string) error) ([]streamset.Info, []string, error) {
	streams, missing, err := listAll(ctx, conn, streamListSubject,
		func(page *listPage[streamset.Info]) []streamset.Info { return page.Streams },
		func(info streamset.Info) string { return info.Config.Name }, accept)
	if err != nil {
		return nil, nil, err
	}
	names, err := ListStreamNames(ctx, conn)
	if err != nil {
		return nil, nil, err
	}
	listed := make([]string, 0, len(streams)+len(missing))
	for _, info := range streams {
		listed = append(listed, info.Config.Name)
	}
	listed = append(listed, missing...)
	var onlyListed, onlyNamed []string
	for _, name := range listed {
		if !slices.Contains(names, name) {
			onlyListed = append(onlyListed, name)
		}
	}
	for _, name := range names {
		if !slices.Contains(listed, name) {
			onlyNamed = append(onlyNamed, name)
		}
	}
	if len(onlyListed) > 0 || len(onlyNamed) > 0 {
		return nil, nil, fmt.Errorf("STREAM.LIST and STREAM.NAMES do not hold the same streams: only STREAM.LIST holds %v, only STREAM.NAMES holds %v", onlyListed, onlyNamed)
	}
	return streams, missing, nil
}

// ListStreamNames is every stream name of the account on conn, from STREAM.NAMES, page by page
// (listAll's rules, accepting no `missing` name).
func ListStreamNames(ctx context.Context, conn *nats.Conn) ([]string, error) {
	names, _, err := listAll(ctx, conn, streamNamesSubject,
		func(page *listPage[string]) []string { return page.Streams },
		func(name string) string { return name }, nil)
	return names, err
}

// ListConsumers is every consumer of stream on conn, from CONSUMER.LIST, page by page (listAll's
// rules, accepting no `missing` name).
func ListConsumers(ctx context.Context, conn *nats.Conn, stream string) ([]*nats.ConsumerInfo, error) {
	consumers, _, err := listConsumers(ctx, conn, stream)
	return consumers, err
}

// listConsumers is ListConsumers with each consumer's configuration from the same answer, by name,
// key by key as the server sent it (listedConsumer), which a leftover of a consumer source is
// judged by (streamset.JudgeSource).
func listConsumers(ctx context.Context, conn *nats.Conn, stream string) ([]*nats.ConsumerInfo, map[string]map[string]json.RawMessage, error) {
	listed, _, err := listAll(ctx, conn, consumerListSubject+stream,
		func(page *listPage[listedConsumer]) []listedConsumer { return page.Consumers },
		func(consumer listedConsumer) string { return consumer.info.Name }, nil)
	if err != nil {
		return nil, nil, err
	}
	consumers := make([]*nats.ConsumerInfo, len(listed))
	configs := make(map[string]map[string]json.RawMessage, len(listed))
	for index := range listed {
		consumers[index] = &listed[index].info
		configs[listed[index].info.Name] = listed[index].config
	}
	return consumers, configs, nil
}

// listedConsumer is one consumer of a CONSUMER.LIST page: nats.go's ConsumerInfo, and its config
// object as the server sent it, key by key, which keeps the keys nats.go's ConsumerConfig drops
// (pause_until and priority_groups among them).
type listedConsumer struct {
	info   nats.ConsumerInfo
	config map[string]json.RawMessage
}

// UnmarshalJSON reads raw, one consumer's info as CONSUMER.LIST answers it, into both forms.
func (c *listedConsumer) UnmarshalJSON(raw []byte) error {
	var whole struct {
		Config map[string]json.RawMessage `json:"config"`
	}
	if err := json.Unmarshal(raw, &whole); err != nil {
		return err
	}
	c.config = whole.Config
	return json.Unmarshal(raw, &c.info)
}
