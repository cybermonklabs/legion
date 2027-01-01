//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const transitionSchemaAdmission = 250 * time.Millisecond

type schemaRecheckCounts struct {
	Passes, Closed int64
}

func schemaRechecksOf(ctx context.Context, server *dispatchProcess) (schemaRecheckCounts, error) {
	body, err := server.tryCallWithin(ctx, http.MethodGet, "/api/v1/artifacts/_test/schema-rechecks", "", http.StatusOK)
	if err != nil {
		return schemaRecheckCounts{}, err
	}
	var fields map[string]int64
	if err := json.Unmarshal(body, &fields); err != nil {
		return schemaRecheckCounts{}, fmt.Errorf("read the schema re-check counts %s: %w", body, err)
	}
	passes, hasPasses := fields["passes"]
	closed, hasClosed := fields["closed"]
	if !hasPasses || !hasClosed {
		return schemaRecheckCounts{}, fmt.Errorf("read the schema re-check counts %s: want both passes and closed", body)
	}
	return schemaRecheckCounts{Passes: passes, Closed: closed}, nil
}

func requireSchemaRechecksKeepTheSocket(t *testing.T, server *dispatchProcess, while string) {
	t.Helper()
	reading := testwait.ReadingContext(t)
	before, err := schemaRechecksOf(reading, server)
	if err != nil {
		t.Fatalf("read the schema re-check counts %s: %v", while, err)
	}
	var counts schemaRecheckCounts
	testwait.Until(t, "two schema admission passes "+while, func() (string, bool) {
		if counts, err = schemaRechecksOf(reading, server); err != nil {
			failOnAnswer(t, err)
			return err.Error(), false
		}
		return fmt.Sprintf("%d passes and %d closed sockets, from %d and %d", counts.Passes, counts.Closed, before.Passes, before.Closed),
			counts.Passes >= before.Passes+2 || counts.Closed != before.Closed
	})
	if counts.Closed != before.Closed {
		t.Errorf("the schema admission passes %s closed %d sockets: %d passes and %d closed, from %d and %d",
			while, counts.Closed-before.Closed, counts.Passes, counts.Closed, before.Passes, before.Closed)
	}
}

const (
	transitionSeed   = "before"
	transitionRender = transitionSeed + "\n"
)

const quickFleetHeartbeat = 2 * quickProcessHeartbeat

func openPageEditor(t *testing.T, server *dispatchProcess, artifactID string, page pageParameters, want string) *docstest.Peer {
	t.Helper()
	address := "ws://127.0.0.1:" + strconv.Itoa(server.port) + "/ws/doc/" + artifactID + "?" + page.query.Encode()
	editor := docstest.Dial(t, address, http.Header{"X-Dispatch-User": {dispatchTestLogin}}, artifactID, crdt.New())
	if _, err := editor.AwaitAuthentication(t, page.token); err != nil {
		t.Fatalf("authenticate the page editor (%s): %v:\n%s", page, err, server.Output.String())
	}
	if err := editor.AwaitText(t, markdown, want); err != nil {
		t.Fatalf("the page editor (%s): %v:\n%s", page, err, server.Output.String())
	}
	return editor
}

func waitForThePreviousBuildToLeaveTheFleet(t *testing.T, builds *twoBuilds) time.Duration {
	t.Helper()
	started := time.Now()
	reading := testwait.ReadingContext(t)
	testwait.Until(t, "the "+builds.previousName()+" to leave the fleet: the registry to hold one live row", func() (string, bool) {
		fleet, err := builds.tryFleet(reading)
		if err != nil {
			failOnAnswer(t, err)
			return err.Error(), false
		}
		return fmt.Sprintf("%d live rows %s after its stop", fleet.live, time.Since(started)), fleet.live == 1
	})
	return time.Since(started)
}

func requireDocumentUnchanged(t *testing.T, builds *twoBuilds, artifactID, want, when string) {
	t.Helper()
	for _, side := range []*dispatchProcess{builds.current(), builds.previous()} {
		if got := side.documentText(t, artifactID); got != want {
			t.Fatalf("%s: the %s renders the document as\n%q\nwant it untouched:\n%q", when, builds.buildName(side), got, want)
		}
	}
}

func requireEditLands(t *testing.T, server *dispatchProcess, artifactID, want, when string) {
	t.Helper()
	reading := testwait.ReadingContext(t)
	testwait.Until(t, fmt.Sprintf("the edit made through the writable socket %s to land: the current build to render %q", when, want), func() (string, bool) {
		got, err := server.tryDocumentText(reading, artifactID)
		if err != nil {
			failOnAnswer(t, err)
			return err.Error(), false
		}
		return got, got == want
	})
}

func awaitAdmissionRecheck(t *testing.T, servers ...*dispatchProcess) {
	t.Helper()
	passes := func(server *dispatchProcess) int64 {
		var rechecks struct{ Passes int64 }
		getJSON(t, server, "/api/v1/artifacts/_test/schema-rechecks", &rechecks)
		return rechecks.Passes
	}
	before := make([]int64, len(servers))
	for i, server := range servers {
		before[i] = passes(server)
	}
	for i, server := range servers {
		testwait.Until(t, fmt.Sprintf("server %d to end a check of its document sockets against the live fleet that began after its pass %d", i+1, before[i]), func() (int64, bool) {
			now := passes(server)
			return now, now > before[i]+1
		})
	}
}

func requirePageAcrossTheDeparture(t *testing.T, builds *twoBuilds, page pageParameters, whileLive string) {
	t.Helper()
	current := builds.current()
	project := uniqueProjectKey(t, "XBT")
	current.createProject(t, project, "Two builds, one leaving")
	_, artifactID := createDocument(t, current, project, "The fleet changes under an open page", transitionRender)

	socket := openDocumentSocket(t, current, artifactID, page)
	if socket.scope != whileLive {
		t.Fatalf("with the %s live, the current build admits a socket of its own page (%s) as %q, want %q",
			builds.previousName(), page, socket.scope, whileLive)
	}

	editor := openPageEditor(t, current, artifactID, page, transitionRender)
	text := transitionSeed
	if whileLive == readOnlyScope {
		const refused = "typed while the previous build was live"
		replaceText(t, editor, transitionSeed, refused)
		held, err := roomRendering(t, editor)
		if err != nil {
			t.Fatalf("read the room after an edit sent through the read-only socket: %v:\n%s", err, current.Output.String())
		}
		if held != transitionRender {
			t.Fatalf("after an edit sent through the read-only socket, the %s's room renders\n%q\nwant it untouched:\n%q", builds.currentName(), held, transitionRender)
		}
		requireDocumentUnchanged(t, builds, artifactID, transitionRender, "an edit sent through the read-only socket")
	} else {
		text = "typed while the previous build was live"
		replaceText(t, editor, transitionSeed, text)
		requireEditLands(t, current, artifactID, text+"\n", "while the previous build was live")
		requireSchemaRechecksKeepTheSocket(t, current, "while the "+builds.previousName()+" was live")
	}
	if socket.closed() {
		t.Errorf("the current build closed the socket it admitted %s while the %s was live: %v", whileLive, builds.previousName(), socket.endErr)
	}
	socket.askRoomForState(t)
	socket.awaitRoomAnswer(t)
	editor.Close()

	stop(t, builds.previous())
	waited := waitForThePreviousBuildToLeaveTheFleet(t, builds)
	t.Logf("the %s left the fleet %s after its stop", builds.previousName(), waited.Round(time.Millisecond))

	reloaded := openDocumentSocket(t, current, artifactID, page)
	if reloaded.scope != writableScope {
		t.Fatalf("once the %s had left the fleet, the current build admits a socket of the same page (%s) as %q, want %q",
			builds.previousName(), page, reloaded.scope, writableScope)
	}

	writing := openPageEditor(t, current, artifactID, page, text+"\n")
	const landed = "typed once the previous build had gone"
	replaceText(t, writing, text, landed)
	requireEditLands(t, current, artifactID, landed+"\n", "once the previous build had gone")
	if reloaded.closed() {
		t.Errorf("the current build closed the socket it admitted writable: %v", reloaded.endErr)
	}
	if whileLive == writableScope && socket.closed() {
		t.Errorf("the current build closed the socket it admitted writable while the %s was live, once that build had left: %v",
			builds.previousName(), socket.endErr)
	}
}

func TestThisBuildsPageIsAdmittedByThePreviousReleasesNumbersWhileItLives(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	builds.heartbeat = quickFleetHeartbeat
	dispatchSlots.reserve(t, 2)
	builds.startPrevious(t, nil)
	builds.startCurrent(t, map[string]string{"DISPATCH_TEST_SCHEMA_ADMISSION_INTERVAL": transitionSchemaAdmission.String()})
	this := builds.documentSides(t)[1]

	fleet := builds.fleet(t)
	ownNumbers := fleet.minVersion == this.manifest.Version && fleet.maxCreatable == this.page.creatable
	whileLive := admittedScope(this, this, fleet)
	if ownNumbers {
		whileLive = writableScope
	}
	t.Logf("with the %s live, the fleet reads version %d and creates up to %d, and this build reads %d and creates up to %d (the fleet reads as this build alone: %t), so its page is admitted %s",
		builds.previousName(), fleet.minVersion, fleet.maxCreatable, this.manifest.Version, this.page.creatable, ownNumbers, whileLive)
	requirePageAcrossTheDeparture(t, builds, this.page, whileLive)

	if alone := builds.fleet(t); alone.minVersion != this.manifest.Version || alone.maxCreatable != this.page.creatable {
		t.Errorf("with the current build alone, the fleet reads version %d and creates up to %d, but its manifest reads %d and creates up to %d: the row compared the fleet with numbers this build does not register",
			alone.minVersion, alone.maxCreatable, this.manifest.Version, this.page.creatable)
	}
}

// A page of each build is open at each server while the previous release serves beside this build,
// and stays open after either has gone: this build once the roll has ended, the previous release
// once the roll was taken back. Each page writes all the time. A server that serves alone holds a
// page read-only that creates more than the server does, so a build that creates more than the
// release before it loses its open pages when a roll is taken back.
func TestThePagesOfBothBuildsWriteBesideEachOtherAndAfterEitherHasGone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		staying  func(*twoBuilds) *dispatchProcess
		departed func(*twoBuilds) *dispatchProcess
	}{
		{"the roll ends", (*twoBuilds).current, (*twoBuilds).previous},
		{"the roll is taken back", (*twoBuilds).previous, (*twoBuilds).current},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			b := newTwoBuilds(t)
			b.heartbeat = quickFleetHeartbeat
			dispatchSlots.reserve(t, 2)
			b.startPrevious(t, nil)
			b.startCurrent(t, nil)
			sides := b.documentSides(t)
			fleet := b.fleet(t)
			t.Logf("the %s reads version %d and its page sends schema_creatable %d; this build reads %d and its page sends %d; the fleet reads %d and creates up to %d",
				b.previousName(), sides[0].manifest.Version, sides[0].page.creatable, sides[1].manifest.Version, sides[1].page.creatable, fleet.minVersion, fleet.maxCreatable)
			project := uniqueProjectKey(t, "BOTH")
			b.current().createProject(t, project, "Two builds and their pages")

			type openPage struct {
				server         *dispatchProcess
				writer         documentSide
				document, text string
				editor         *docstest.Peer
			}
			var pages []*openPage
			writes := func(page *openPage, when string) {
				t.Helper()
				select {
				case <-page.editor.Ended:
					t.Fatalf("%s, the %s has closed the open page of the %s (%s) with code %d, and whoever types loses the cursor",
						when, b.buildName(page.server), page.writer.name, page.writer.page, page.editor.CloseCode())
				default:
				}
				next := "typed " + when
				replaceText(t, page.editor, page.text, next)
				requireEditLands(t, page.server, page.document, next+"\n", when)
				page.text = next
			}
			staying, departed := row.staying(b), row.departed(b)
			own := sides[slices.IndexFunc(sides, func(side documentSide) bool { return side.process == staying })]
			for _, server := range []*dispatchProcess{staying, departed} {
				for _, writer := range sides {
					_, document := createDocument(t, b.current(), project, "A document open at the "+b.buildName(server)+" on a page of the "+writer.name, transitionRender)
					if scope := openDocumentSocket(t, server, document, writer.page).scope; scope != writableScope {
						t.Fatalf("while both serve, the %s admits a page of the %s (%s) as %q, want %q: a page writes where every server reads what it creates, and it reads what every server creates. "+
							"Let this release read what is new and leave its creation to the next one: raise that element's creatable_since in pmdoc/schema/blocks.json.",
							b.buildName(server), writer.name, writer.page, scope, writableScope)
					}
					page := &openPage{server: server, writer: writer, document: document, text: transitionSeed, editor: openPageEditor(t, server, document, writer.page, transitionRender)}
					writes(page, "while both serve")
					pages = append(pages, page)
				}
			}

			stop(t, departed)
			waitForThePreviousBuildToLeaveTheFleet(t, b)
			awaitAdmissionRecheck(t, staying)
			for _, page := range pages {
				if page.writer.page.creatable > own.page.creatable {
					if scope := openDocumentSocket(t, staying, page.document, page.writer.page).scope; scope != readOnlyScope {
						t.Errorf("once it serves alone, the %s admits a page of the %s (%s), which creates more than it, as %q, want %q", own.name, page.writer.name, page.writer.page, scope, readOnlyScope)
					}
					continue
				}
				if page.server != staying {
					page.server, page.editor = staying, openPageEditor(t, staying, page.document, page.writer.page, page.text+"\n")
				}
				writes(page, "after more than a live window of one server alone")
			}
		})
	}
}

// A document that holds the link around a picture is read-only for a page that does not know the
// link, since the page would drop it. That is judged when the page connects: a page that has a
// document open when its first linked picture arrives writes on, and the picture keeps its link
// beside what the page types, until the page connects again. A page that knows the link writes
// there, before and after. A page that does not know it stands beside those of the two builds,
// since the previous release can know the link. This build serves alone: the rule is its own, and
// what the previous release's page sends stands in the files of that build. Where that page creates
// more than this build, as after a rollback, it is read-only from its first connection for that
// reason alone, and nobody types in it.
func TestAPageThatWouldDropAPicturesLinkIsReadOnlyWhereTheDocumentHoldsOneAsItConnects(t *testing.T) {
	t.Parallel()
	builds := &twoBuilds{dispatchPair: newPair(t), build: openPreviousBuild(t)}
	dispatchSlots.reserve(t, 1)
	builds.b = builds.startProcess(t, map[string]string{"DISPATCH_TEST_PROCESS_HEARTBEAT": quickFleetHeartbeat.String()})
	current := builds.current()
	current.waitHealthy(t)
	project := uniqueProjectKey(t, "LPG")
	current.createProject(t, project, "A linked picture and two pages")
	const linked = "[![x](i.png \"t\")](https://u.com \"lt\")"
	sides := builds.documentSides(t)
	own, older := sides[1], sides[1]
	older.name = "release before linked pictures"
	for older.manifest.readsLinkedImages() {
		older.manifest.Version--
	}
	older.page = older.manifest.page(true)
	type openPage struct {
		side       documentSide
		artifactID string
		editor     *docstest.Peer
	}
	var pages []openPage
	for _, side := range append(sides, older) {
		_, artifactID := createDocument(t, current, project, "A document that takes a linked picture under a page of the "+side.name, transitionRender)
		if side.page.creatable > own.page.creatable {
			if first := openDocumentSocket(t, current, artifactID, side.page); first.scope != readOnlyScope {
				t.Errorf("this build admits a page of the %s (%s), which creates more than it, at its first connection as %q, want %q", side.name, side.page, first.scope, readOnlyScope)
			}
		}
		pages = append(pages, openPage{side: side, artifactID: artifactID, editor: openPageEditor(t, current, artifactID, side.page, transitionRender)})
		appendParagraph(t, current, artifactID, linked)
	}
	awaitAdmissionRecheck(t, current)
	for _, page := range pages {
		side := page.side
		t.Run("a page of the "+side.name, func(t *testing.T) {
			createsMore := side.page.creatable > own.page.creatable
			want := readOnlyScope
			if side.manifest.readsLinkedImages() && !createsMore {
				want = writableScope
			}
			select {
			case <-page.editor.Ended:
				t.Fatalf("this build closed the open page of the %s (%s) with code %d once a linked picture arrived, and whoever types loses the cursor", side.name, side.page, page.editor.CloseCode())
			default:
			}
			if !createsMore {
				const typed = "typed above the picture"
				replaceText(t, page.editor, transitionSeed, typed)
				requireEditLands(t, current, page.artifactID, withParagraph(typed+"\n", linked), "above a linked picture that arrived under the open page")
			}

			if again := openDocumentSocket(t, current, page.artifactID, side.page); again.scope != want {
				t.Errorf("this build admits a page of the %s (%s) that connects to a document with a linked picture as %q, want %q", side.name, side.page, again.scope, want)
			}
		})
	}
}
