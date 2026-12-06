// landing_parts.go runs a landing's database parts: landingDatabaseParts reads them beside each
// other, at most landingPartsAtOnce at once, in the order they started, and landingPart keeps one
// part's failure out of the rest of the answer.
//
// The database parts run beside each other, at most landingPartsAtOnce at once
// (landingDatabaseParts), which holds a landing to fewer of the shared pool's connections than a
// cold page took that read the same parts from their routes. Beside each other they answer in
// about the time of their slowest group. Each part reads on a goroutine and a connection mark of
// its own (store.ForConcurrentRead), as the service parts below do: the request's own mark takes
// one pooled connection at a time (store.ErrNestedAcquire, which register's mark enforces), so two
// parts reading on it would refuse each other, where on a mark of its own each part takes one
// connection and the pool still refuses it a second.
//
// A part that needs another part's answer starts once that answer is in: the issue's documents,
// its documents' blocks, its coverage, its project's architecture sources and its decision changes
// once the issue is read, and the decision changes once its decisions are too; the row the Inbox
// opens once the inbox and the threads it is picked from are, and each of that row's reads once
// what names it is (landingInboxOpenedReads); and the rest of a project document's page once its
// document is. The parts that need nothing of each other start at once, so they all share the
// bound, and take their places in the order they started (landingDatabaseParts): first the part a
// page's longest chain waits on - the issue, the Inbox's threads beside the shell's inbox, a
// project document - then the shell's, then the rest of the page's (getLanding says why). A part's
// texts register with the page's display tree reader on the request's goroutine, once the part
// has answered, because a reader takes its registrations on one goroutine (displayTreeReader); the
// coverage, whose read registers its texts as it reads, reads over a reader of its own. The
// landing waits for every part it started before it writes its answer, a cancelled request's
// included, and again as it returns, a panic's included, so no part outlives the response.
//
// The parts a service outside the database answers run beside the database parts too, but
// outside landingPartsAtOnce and under a bound of their own: the agents and the subscribers,
// which the Envoy listener answers, the credential requests, which the secrets broker answers,
// and the issue's check results, whose read reads GitHub. Each starts before the first database
// part, on a goroutine and a connection mark of its own, and is left null when its service has
// not answered within landingServiceBound (landingServicePart). Read in line with the rest, a
// listener, a broker or GitHub that accepted the connection and never answered held the whole
// landing for each client's own window in turn, and with it the first paint of every cold page.
//
// The listener answers the route roster too, which the agents and every database part that shows
// a route read: the landing reads it once, under the same bound, for all of them
// (startLandingRoster).
package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// landingPartsAtOnce is how many of a landing's database parts read at once
// (landingDatabaseParts).
//
// Each part that reads holds one connection of the shared pool, whose store.sharedPoolSize - 64,
// set in internal/dispatch/store/pool.go and made the pool's MaxConns by store.Open - serves every
// request the process takes. A cold page that reads these parts from their routes instead, as the
// dashboard does where it reads no landing, sends each wave's reads side by side, each a request
// that holds a connection while it reads, so a landing that holds four holds fewer than that page
// does. Unbounded, one landing would hold a connection for every part it can start at once -
// fifteen for an issue landing at tab=conversation before its issue has answered - and a few cold
// pages together would hold most of the pool from every other request. Four at a time, the parts
// still answer in about the time of their slowest group rather than in their sum.
const landingPartsAtOnce = 4

// landingPart keeps one part's failure out of the rest of the answer: the part is left at its
// zero value, which the response encodes as null, and the dashboard reads that part from the
// route it stands in for.
//
// A failure is logged with the part's name, so an operator reading the log sees which read failed
// on a landing that answered 200. Two kinds of null are no failure and are not logged, since the
// routes the landing stands in for log neither, and a warn line an operator reads must be a read
// that went wrong:
//
//   - A not-found (landingNotFound): an issue key that is no issue, a slug that is no document of
//     the project, a filename two documents of the project share, a slug that names a file,
//     which has no text and no blocks. Each is the caller's own miss, which the route answers
//     404, 400 NOT_DOCUMENT or 400 ARTIFACT_REFERENCE_AMBIGUOUS and writes no line for; logged,
//     every visit to an issue that was never filed or a document since renamed would write one.
//   - A part read once the request's own context had ended (ctx is the request's): the page went
//     away, and every part not yet read fails on that alone. The head read above the parts skips
//     such a request for the same reason (getLanding). Logged, one closed tab would write a line
//     for each part the landing had not reached, as many as the landing's timing left unread,
//     which TestLandingWarnsOfNoPartACancelledRequestLeftOut refuses for an issue landing
//     cancelled at its first listener read.
//
// Every other failure is logged: a service's refusal, a query that failed, a broker answer that
// did not decode. A part whose service did not answer within landingServiceBound is logged once,
// as late, by landingServicePart.wait rather than here, so a slow service reads as slow.
//
// Every name below is prefixed with the arm of the answer it belongs to - `shell.`, `issue.`,
// `board.`, `inbox.`, and `document.` for a project document's page - and nothing else is. The
// issue page's own primary document and the project document page both read a document, and
// without the prefix both would log `document.artifact`, `document.text` and `document.blocks`,
// so an operator could not tell which of the two pages had failed. One prefix per arm answers
// that for every part at once - the issue page's document is `issue.document.artifact` - rather
// than renaming the three colliding names and leaving the next pair to collide.
//
// The value is returned as it was read, so a part is the same whether it is logged or not. The
// zero value a failure returns is the nil the response encodes as null, which is why each caller
// assigns what this answers straight into its field: on an error the field is set to the nil it
// already held.
func landingPart[T any](ctx context.Context, name string, value T, err error) T {
	if err == nil {
		return value
	}
	if ctx.Err() == nil && !landingNotFound(err) {
		slog.Warn("dispatch: the landing left a part out", "part", name, "error", err)
	}
	var none T
	return none
}

// landingAddressed answers the address of value with err as they came: a part whose field holds a
// pointer reads through a loader that answers a value, and passes that loader's answer here
// whole. A failed read's value is the address of its zero value, which landingPart drops for the
// nil it answers on any error.
func landingAddressed[T any](value T, err error) (*T, error) {
	return &value, err
}

// landingNotFound is whether err is a part's not-found: what the route the part stands in for
// answers 404, 400 NOT_DOCUMENT or 400 ARTIFACT_REFERENCE_AMBIGUOUS for, which no route logs
// (writeHandlerError logs an apiError only when it is a 500). The loaders report one in four
// ways, and each is taken here: readIssue answers pgx.ErrNoRows for an issue key that is no
// issue, which writeHandlerError answers 404 NOT_FOUND; loadArtifactByDocumentReference answers a
// 404 ARTIFACT_NOT_FOUND apiError for a slug that is no document, and a 400
// ARTIFACT_REFERENCE_AMBIGUOUS apiError for a filename two documents of the project share, which
// the caller must name by one of the slugs that refusal lists; and loadArtifactText and
// loadArtifactBlocks answer a 400 NOT_DOCUMENT apiError for an artifact that is a file. An
// apiError whose code /api/v1 answers 404 is taken whatever the code, since the code only names
// what was missing: the landing is a /api/v1 route.
func landingNotFound(err error) bool {
	if errors.Is(err, pgx.ErrNoRows) {
		return true
	}
	var refused *apiError
	if !errors.As(err, &refused) {
		return false
	}
	return refused.code.V1Status() == http.StatusNotFound || refused.code == apicode.NotDocument ||
		refused.code == apicode.ArtifactReferenceAmbiguous
}

// landingDatabaseParts is one landing's database parts on their way. Each part reads on a
// goroutine of its own once it holds one of landingPartsAtOnce places, and gives its place back
// once its read has answered (startLandingDatabasePart). request is the landing's context, the
// request's with the landing's roster read (startLandingRoster): every part's context derives from
// it, so the request's end ends every part, and a part that shows a route takes that roster read.
//
// The places go in the order the parts were started, which getLanding chooses (it says why). Were
// every part's goroutine to ask for a place as it ran, the parts would take the places in the
// order the scheduler runs their goroutines, which is no order the start sets: a part started
// later - one of the shell's - could read before the issue the issue page's longest chain waits
// on, and hold that chain back by its read. So a part asks for a place only once the part started
// before it has taken one, or has stopped waiting for one because the request ended: one part at a
// time asks, in the order they started, and the request's goroutine, which starts them all, waits
// on none of it.
type landingDatabaseParts struct {
	request context.Context
	// watch is the server's landingPartWatch, nil outside tests.
	watch landingPartWatch
	// places holds one value for each part reading now: a part sends one before its read and
	// takes it back after, so a part past landingPartsAtOnce waits for a place.
	places chan struct{}
	// last closes once the part started last has taken its place, or has stopped waiting for one
	// because the request ended, and the part started next asks for a place only then. The
	// request's goroutine, which starts every part, is the only one that reads or writes it.
	last chan struct{}
	// running counts the parts started and not yet ended, which join waits for.
	running sync.WaitGroup
}

// newLandingDatabaseParts is the database parts of the landing whose context is ctx, none started,
// each shown to the server's landingPartWatch as it reads.
func (s *server) newLandingDatabaseParts(ctx context.Context) *landingDatabaseParts {
	// No part is started before the first, which asks for its place at once.
	first := make(chan struct{})
	close(first)
	return &landingDatabaseParts{
		request: ctx,
		watch:   s.landingPartWatch,
		places:  make(chan struct{}, landingPartsAtOnce),
		last:    first,
	}
}

// join waits until every part started on parts has ended. getLanding calls it before it writes its
// answer, whether or not its request has ended, and defers it too, so a panic on the request's
// goroutine waits for them as well: no part's goroutine outlives the response. A part whose
// request ended stops waiting for its place and reads nothing, and a read under way fails on its
// ended context.
func (parts *landingDatabaseParts) join() {
	parts.running.Wait()
}

// place waits for turn, which closes once the part started before this one holds its place, and
// then for a place, and answers whether the part holds one: it holds none where ctx, the part's,
// ended first.
func (parts *landingDatabaseParts) place(ctx context.Context, turn <-chan struct{}) bool {
	select {
	case <-turn:
	case <-ctx.Done():
		return false
	}
	select {
	case parts.places <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

// landingDatabasePart is one database part of a landing, read beside the others
// (startLandingDatabasePart). A part never started - one its page does not read, or reads only
// for an answer it did not get - is nil, and wait answers null at once.
type landingDatabasePart[T any] struct {
	// done closes once the part has ended, and value then holds what landingPart kept of its read.
	done  chan struct{}
	value T
}

// startLandingDatabasePart starts read as the part called name, one of parts, and answers the part
// wait takes its answer from. read runs on a goroutine of its own, on the landing's context with a
// connection mark of its own (store.ForConcurrentRead), once it holds one of landingPartsAtOnce
// places, which it asks for once every part started before it has taken one (landingDatabaseParts),
// and calls the function its route calls: it reads nothing of another part and registers no text
// with the page's reader, which its caller does on the request's goroutine once the part has
// answered (displayTreeReader). Its answer goes through landingPart as it ends, so a read that
// failed is logged once, however many wait on it.
//
// It is called on the request's goroutine, which holds no pooled connection then: the landing reads
// nothing of the database on that goroutine but the page's display trees, which it resolves once
// it has started its last part. A request that held one would be refused the part's mark, which is
// a bug, and the part is left out and logged as any read that failed. It is a function rather than
// a method of parts because a method cannot take a type parameter of its own.
func startLandingDatabasePart[T any](parts *landingDatabaseParts, name string, read func(context.Context) (T, error)) *landingDatabasePart[T] {
	part := &landingDatabasePart[T]{done: make(chan struct{})}
	marked, err := store.ForConcurrentRead(parts.request)
	if err != nil {
		part.value = landingPart(parts.request, name, part.value, err)
		close(part.done)
		return part
	}
	turn, placed := parts.last, make(chan struct{})
	parts.last = placed
	parts.running.Go(func() {
		defer close(part.done)
		held := parts.place(marked, turn)
		// The part started next asks for its place now.
		close(placed)
		var value T
		var err error
		if held {
			// The server's watch, where it has one, is called before the read and what it answers
			// after, before the part gives its place back.
			ended := func() {}
			if parts.watch != nil {
				ended = parts.watch(marked, name)
			}
			value, err = read(marked)
			ended()
			<-parts.places
		} else {
			// The request ended before the part had a place: it reads nothing, and fails as a read
			// on the ended context would, which landingPart does not log.
			err = marked.Err()
		}
		part.value = landingPart(parts.request, name, value, err)
	})
	return part
}

// wait answers the part once it has ended: what its read answered, or null for a read that failed
// or a request that ended first (landingPart). Any number of callers may wait on one part.
func (part *landingDatabasePart[T]) wait() T {
	if part == nil {
		var none T
		return none
	}
	<-part.done
	return part.value
}

// landingPartWatch sees one database part of a landing as it reads: it is called on the part's
// goroutine once the part holds its place, before the part's read, with the part's context and
// name, and what it answers is called once that read has answered, before the part gives its place
// back. A watch that waits before it answers holds the part's read and its place for that long
// (TestLandingReadsItsDatabasePartsBesideEachOtherAtMostFourAtOnce). The server holds it
// (server.landingPartWatch), nil but on a test's own server, rather than the package, because the
// package's tests run beside each other, and a watch every landing of the process read would hold
// every other test's landings too.
type landingPartWatch func(ctx context.Context, name string) (ended func())
