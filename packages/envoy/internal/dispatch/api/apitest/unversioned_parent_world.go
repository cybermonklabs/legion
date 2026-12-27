package apitest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// The outcomes of c-unversioned-parent: what the rows the second reader may not read change in the
// parent of a readable risk, lens or finding that stands, with no version, on the address a
// document's block had before the document moved away.
const (
	UnversionedAppearing    = "appearing"
	UnversionedDisappearing = "disappearing"
	UnversionedChanged      = "changed"
	UnversionedReverse      = "reverse"
)

const (
	unversionedParentSeed = "c-unversioned-parent"

	unversionedHiddenItem    = "hidden item"
	unversionedHiddenBlock   = "hidden block"
	unversionedReservedBlock = "reserved block"

	unversionedFirst  = "first"
	unversionedSecond = "second"
)

var unversionedParentCases = []struct {
	outcome, trigger string
	beside, standing bool
}{
	{UnversionedAppearing, unversionedHiddenItem, false, false},
	{UnversionedAppearing, unversionedHiddenBlock, false, false},
	{UnversionedAppearing, unversionedReservedBlock, false, false},
	{UnversionedDisappearing, unversionedHiddenItem, true, false},
	{UnversionedDisappearing, unversionedReservedBlock, true, false},
	{UnversionedChanged, unversionedHiddenItem, false, true},
	{UnversionedChanged, unversionedHiddenBlock, false, true},
	{UnversionedChanged, unversionedReservedBlock, false, true},
	{UnversionedReverse, unversionedHiddenItem, true, true},
	{UnversionedReverse, unversionedReservedBlock, true, true},
}

// UnversionedParentKinds are the kinds c-unversioned-parent seeds, each in a world of its own.
var UnversionedParentKinds = []string{graphstore.KindRisk, graphstore.KindLens, graphstore.KindLensBlock}

// UnversionedParent is a parent as a normalized answer holds it, the zero value where it holds
// none.
type UnversionedParent struct {
	ID  string
	Ref string
}

// UnversionedParentCase is one combination of a kind, an outcome and a trigger: the issue of its
// own that its items cite, the item whose parent it is about, and what the database holds of the
// addresses the items stand on, read from the stored rows once the seed is written.
type UnversionedParentCase struct {
	Name    string
	Outcome string
	Trigger string
	Issue   string
	Subject string

	subject  string
	address  string
	lookups  []unversionedLookup
	moved    UnversionedParent
	standing UnversionedParent
}

type unversionedLookup struct {
	address  string
	readable bool
}

// UnversionedParentWorld is what one seed of c-unversioned-parent wrote into one database for
// Kind.
type UnversionedParentWorld struct {
	*ReferencesAccessWorld
	Kind  string
	Cases []UnversionedParentCase
}

// SeedUnversionedParents writes the cases of kind, each on an issue, documents and a block address
// of its own.
func SeedUnversionedParents(t testing.TB, client Client, database ReferencesAccessDatabase, kind string) *UnversionedParentWorld {
	t.Helper()
	return seedUnversionedParents(newReferencesAccessSeeder(t, client, database, unversionedParentSeed, nil), kind)
}

// SeedUnversionedParentsWithout writes the same rows in the same order less those the second reader
// may not read, and the ties that place an item on a block she may not read. full is the full
// seed's world.
func SeedUnversionedParentsWithout(t testing.TB, client Client, database ReferencesAccessDatabase, full *UnversionedParentWorld) *UnversionedParentWorld {
	t.Helper()
	return seedUnversionedParents(newReferencesAccessSeeder(t, client, database, unversionedParentSeed, full.ReferencesAccessWorld), full.Kind)
}

func seedUnversionedParents(s *referencesAccessSeeder, kind string) *UnversionedParentWorld {
	s.t.Helper()
	s.projects(false)
	s.issue("old issue", false, referencesAccessPublic, "The issue the moved documents leave", "", "")
	s.issue("new issue", false, referencesAccessPublic, "The issue the moved documents enter", "", "")
	s.issue("other issue", false, referencesAccessPublic, "The issue of the documents that stay", "", "")
	s.issue("private issue", true, referencesAccessPrivate, "The issue of P", "", "")
	s.document("open document", false, "other issue", "open.md", unversionedNote(unversionedFirst, "An open note."))
	s.document("reserved document", false, "other issue", "reserved.md", s.unless(unversionedNote(unversionedFirst, "A kept note."), unversionedNote(unversionedSecond, "A reserved note.")))
	s.write("reserved note", true, func() {
		s.reserve("the reserved note", refs.BlockNodeKind, s.blockAt("reserved document", unversionedSecond))
	})
	s.document("private document", true, "private issue", "private.md", unversionedNote(unversionedFirst, "A private note."))

	world := &UnversionedParentWorld{Kind: kind}
	for index, seeded := range unversionedParentCases {
		name := strings.Join([]string{kind, seeded.outcome, seeded.trigger}, " ")
		issue, moved, standing := name+" issue", name+" moved document", name+" standing document"
		s.issue(issue, false, referencesAccessPublic, "The issue the items of the case cite", "", "")
		file := strings.ReplaceAll(name, " ", "-") + ".md"
		onMoved := seeded.outcome == UnversionedDisappearing || seeded.outcome == UnversionedReverse
		first, second := "The first note, which an item stands on.", "The second note, which goes with the document."
		edited := []string{first, second}
		content := unversionedNote(unversionedFirst, first) + unversionedNote(unversionedSecond, second)
		if s.without && onMoved && seeded.trigger == unversionedReservedBlock {
			edited, content = edited[:1], unversionedNote(unversionedFirst, first)
		}
		s.document(moved, false, "old issue", file, content)
		address := s.blockAt(moved, unversionedFirst)
		s.write(name+" document moves", false, func() {
			tx := s.begin("move the document of " + name)
			defer tx.Rollback(s.t.Context())
			s.moveDocument(tx, s.world.documents[moved], s.world.keys["new issue"])
			s.commit(tx, "move the document of "+name)
		})
		// The edit changes every note: the index gives a block its node at the document's new address
		// where the edit changed the block's text.
		s.write(name+" document edited", false, func() {
			var ops []map[string]string
			for _, note := range edited {
				ops = append(ops, map[string]string{"op": "replace", "find": note, "with": note + " It was edited after the move."})
			}
			s.send("edit the document of "+name, http.MethodPost, "/api/v1/artifacts/"+s.world.documents[moved]+"/edits",
				map[string]any{"ops": ops, "summary": "Edit each note"}, http.StatusOK)
		})
		if seeded.standing {
			s.document(standing, false, "old issue", file, unversionedNote(unversionedFirst, "Another note, at the address the first one had."))
		}

		item := func(role string, hidden bool, project string, tie bool, block string) string {
			return s.placedItem(name+" "+role, hidden, kind, 10*index+slices.Index([]string{"subject", "beside", "trigger"}, role), project, issue, tie, block)
		}
		subject := item("subject", false, referencesAccessPublic, true, address)
		if seeded.beside {
			item("beside", false, referencesAccessPublic, true, s.blockAt("open document", unversionedFirst))
		}
		switch hiddenRow := !s.without; seeded.trigger {
		case unversionedHiddenItem:
			block := s.blockAt("open document", unversionedFirst)
			if onMoved {
				block = s.blockAt(moved, unversionedSecond)
			}
			item("trigger", true, referencesAccessPrivate, true, block)
		case unversionedHiddenBlock:
			item("trigger", false, referencesAccessPublic, hiddenRow, s.hiddenBlockAt("private document", unversionedFirst))
		case unversionedReservedBlock:
			document := "reserved document"
			if onMoved {
				document = moved
				s.write(name+" second note reserved", true, func() {
					s.reserve("the second note of "+name, refs.BlockNodeKind, s.blockAt(moved, unversionedSecond))
				})
			}
			item("trigger", false, referencesAccessPublic, hiddenRow, s.hiddenBlockAt(document, unversionedSecond))
		}
		world.Cases = append(world.Cases, UnversionedParentCase{
			Name: name, Outcome: seeded.outcome, Trigger: seeded.trigger, Issue: s.world.keys[issue], Subject: subject,
			subject: name + " subject", address: address,
		})
	}
	world.ReferencesAccessWorld = s.finish()
	for index := range world.Cases {
		world.readStored(s, &world.Cases[index])
	}
	return world
}

func (s *referencesAccessSeeder) unless(kept, hidden string) string {
	if s.without {
		return kept
	}
	return kept + hidden
}

// unversionedNote is a note block under an id of its writer's, so that a document written later at
// the same address can hold the same block.
func unversionedNote(id, text string) string {
	return ":::callout{#" + id + " kind=\"note\" title=\"\"}\n" + text + "\n:::\n"
}

func (s *referencesAccessSeeder) blockAt(document, id string) string {
	s.t.Helper()
	var address string
	if err := s.database.QueryRow(s.t.Context(), `select node_address from document_blocks where artifact_id = $1::uuid and block_id = $2`,
		s.world.documents[document], id).Scan(&address); err != nil {
		s.t.Fatalf("read the block %s of %s: %v", id, document, err)
	}
	return address
}

func (s *referencesAccessSeeder) hiddenBlockAt(document, id string) string {
	s.t.Helper()
	if s.without {
		return ""
	}
	return s.blockAt(document, id)
}

func (s *referencesAccessSeeder) placedItem(label string, hidden bool, kind string, number int, project, issue string, tie bool, block string) string {
	s.t.Helper()
	id := fmt.Sprintf("98820000-0000-4000-8000-%012d", number+1)
	stored := kind
	s.write(label, hidden, func() {
		s.value(id, label)
		node := func(kind, id string) graphstore.Node {
			return graphstore.Node{
				Kind: kind, ID: id, Supertag: kind, Visibility: graphstore.VisibilityProject, State: graphstore.StateLive,
				Project: project, MadeAt: s.at(), MadeBy: s.firstReader(), SourceEvent: graphstore.NoEvent,
			}
		}
		address := refs.StoreRef(kind, id)
		if kind == graphstore.KindLensBlock {
			s.seedNodes("the lens of "+label, node(graphstore.KindLens, id))
			address = refs.BlockRef(refs.StoreRef(graphstore.KindLens, id), "f1")
			stored, id = refs.StoredKindOf(kind), graphstore.FindingID(id, "f1")
		}
		s.hold(label, address)
		s.seedNodes(label, node(stored, id))
		if tie {
			s.seedTuples("the block "+label+" stands on", graphstore.Tuple{
				FromKind: stored, FromID: id, Kind: graphstore.TuplePartOf, ToKind: refs.BlockNodeKind, ToID: block,
				At: s.at(), Who: s.firstReader(), SourceEvent: graphstore.NoEvent, Asserted: true,
			})
		}
		s.link("cite the issue from "+label, kind, id, issue)
	})
	return id
}

func (w *UnversionedParentWorld) readStored(s *referencesAccessSeeder, c *UnversionedParentCase) {
	s.t.Helper()
	ctx, stored := s.t.Context(), refs.StoredKindOf(w.Kind)
	tx := s.begin("read the stored rows of " + c.Name)
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `
		select placed.to_id, item.project_key = $4
			and not exists (select 1 from graph_nodes held where held.kind = 'block' and held.id = placed.to_id and held.visibility = 'author')
			and exists (select 1 from document_blocks b join artifacts a on a.id = b.artifact_id
				where placed.to_id in (b.node_id, b.node_address) and a.project_key = $4)
		from refs cited
		join graph_nodes item on item.kind = $3 and item.id = cited.from_id and item.attributes = '{}'
		join graph_tuples placed on placed.from_kind = item.kind and placed.from_id = item.id and placed.kind = 'part_of' and placed.to_kind = 'block'
		where cited.to_kind = 'issue' and cited.to_id = $1 and cited.from_kind = $2
		order by placed.seq`, c.Issue, w.Kind, stored, referencesAccessPublic)
	if err != nil {
		s.t.Fatalf("read the addresses the items of %s stand on: %v", c.Name, err)
	}
	for rows.Next() {
		var lookup unversionedLookup
		if err := rows.Scan(&lookup.address, &lookup.readable); err != nil {
			s.t.Fatalf("read an address of %s: %v", c.Name, err)
		}
		c.lookups = append(c.lookups, lookup)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		s.t.Fatalf("read the addresses the items of %s stand on: %v", c.Name, err)
	}

	rows, err = tx.Query(ctx, `
		select b.block_id, a.issue_key, a.slug, a.ref_key = split_part(b.node_id, '#', 1), a.project_key, b.node_address,
			coalesce((select node.visibility from graph_nodes node where node.kind = 'block' and node.id = b.node_address), '')
		from document_blocks b join artifacts a on a.id = b.artifact_id
		where b.node_id = $1 order by b.created_at`, c.address)
	if err != nil {
		s.t.Fatalf("read the documents that held the address of %s: %v", c.Name, err)
	}
	defer rows.Close()
	for rows.Next() {
		var block, issue, slug, project, current, visibility string
		var stands bool
		if err := rows.Scan(&block, &issue, &slug, &stands, &project, &current, &visibility); err != nil {
			s.t.Fatalf("read a document that held the address of %s: %v", c.Name, err)
		}
		if project != referencesAccessPublic || visibility == graphstore.VisibilityAuthor {
			s.t.Fatalf("%s: the document of %s that held %s is of %s, its block %q, want one the second reader may read", c.Name, issue, c.address, project, visibility)
		}
		parent := UnversionedParent{ID: w.normalizeText(c.address, w.labels()), Ref: w.normalizeText(refs.BlockRef("dispatch://"+issue+"/artifact/"+slug, block), w.labels())}
		held := &c.moved
		if stands {
			held = &c.standing
		} else if current == c.address {
			s.t.Fatalf("%s: the document that left %s was not indexed again", c.Name, c.address)
		}
		if held.ID != "" {
			s.t.Fatalf("%s: two documents of one part held %s", c.Name, c.address)
		}
		*held = parent
	}
	if err := rows.Err(); err != nil {
		s.t.Fatalf("read the documents that held the address of %s: %v", c.Name, err)
	}
	if c.moved.ID == "" || (c.standing.ID != "") != (c.Outcome == UnversionedChanged || c.Outcome == UnversionedReverse) {
		s.t.Fatalf("%s: the documents that held %s are %+v, moved, and %+v, standing there", c.Name, c.address, c.moved, c.standing)
	}
	s.t.Logf("%s in %s's database: the subject stands on %s, with no version; the items of its issue stand on %+v; the moved document gives %s, the one standing there %q",
		c.Name, map[bool]string{false: "the full seed", true: "the seed without the second reader's rows"}[s.without], c.address, c.lookups, c.moved.Ref, c.standing.Ref)
}

// Parent is the parent the subject of c has where a read looks up together the addresses its reader
// may read, or the subject's own alone where the read is of the subject: of one address, the
// document that moved away; of several, the one that stands at the address now, else the moved one
// where an address of it as it stands is among them, else none.
func (c UnversionedParentCase) Parent(reader string, alone bool) UnversionedParent {
	parent, _ := c.parentAt(c.addresses(reader == ReferencesAccessFirstReader, alone))
	return parent
}

// BaselineParent is the parent the baseline's own lookup gives the subject, which takes in every
// address whoever reads, once the order between two documents that held one address is the one
// Parent states; and every parent that lookup may answer, since the baseline states no order
// between two documents its lookup reaches.
func (c UnversionedParentCase) BaselineParent(alone bool) (UnversionedParent, []UnversionedParent) {
	return c.parentAt(c.addresses(true, alone))
}

func (c UnversionedParentCase) addresses(every, alone bool) []string {
	if alone {
		return []string{c.address}
	}
	var addresses []string
	for _, lookup := range c.lookups {
		if (every || lookup.readable) && !slices.Contains(addresses, lookup.address) {
			addresses = append(addresses, lookup.address)
		}
	}
	return addresses
}

func (c UnversionedParentCase) parentAt(addresses []string) (UnversionedParent, []UnversionedParent) {
	reached := len(addresses) == 1
	for _, address := range addresses {
		document, _, _ := strings.Cut(address, "#")
		placed, _, _ := strings.Cut(c.address, "#")
		reached = reached || document != placed && strings.HasSuffix(document, placed[strings.Index(placed, "/"):])
	}
	var eligible []UnversionedParent
	if reached {
		eligible = append(eligible, c.moved)
	}
	if c.standing.ID != "" {
		eligible = append(eligible, c.standing)
	}
	switch {
	case len(eligible) == 0:
		return UnversionedParent{}, []UnversionedParent{{}}
	case len(addresses) == 1:
		return c.moved, eligible
	case c.standing.ID != "":
		return c.standing, eligible
	}
	return c.moved, eligible
}

// UnversionedParentRead is a read of c-unversioned-parent: a read of the issue of one case, which
// looks up the addresses of all its items together, or of its subject alone.
type UnversionedParentRead struct {
	ReferencesAccessRead
	Case  UnversionedParentCase
	Alone bool

	listed bool
}

// ParentReads are the reads of every case, as each full member reads: the whole read into and out of
// the case's issue and of its subject, and the backlinks read of the issue.
func (w *UnversionedParentWorld) ParentReads() []UnversionedParentRead {
	var reads []UnversionedParentRead
	for _, c := range w.Cases {
		add := func(name, path string, backlinks, alone, listed bool) {
			for _, reader := range []string{ReferencesAccessFirstReader, ReferencesAccessSecondReader} {
				reads = append(reads, UnversionedParentRead{Case: c, Alone: alone, listed: listed, ReferencesAccessRead: ReferencesAccessRead{
					Name: name + " as " + reader, Method: http.MethodGet, Path: path, Login: reader,
					Backlinks: backlinks, Readable: true, FirstReaderStatus: http.StatusOK,
				}})
			}
		}
		for _, version := range []string{"v1", "v2"} {
			for _, node := range []struct {
				label, address string
				alone          bool
			}{{c.Name + " issue", "dispatch://" + c.Issue, false}, {c.subject, w.address(c.subject), true}} {
				for _, direction := range []string{"to", "from"} {
					add(fmt.Sprintf("GET /api/%s/references %s=%s", version, direction, node.label),
						"/api/"+version+"/references?"+direction+"="+url.QueryEscape(node.address), false, node.alone, node.alone || direction == "to")
				}
			}
		}
		add("GET /api/v1/issues/{key}/references of "+c.Name+" issue", "/api/v1/issues/"+c.Issue+"/references", true, false, true)
		for _, relation := range []string{"links", "linked_from", "members"} {
			add("GET /api/v2/issues/{key}/references relation="+relation+" of "+c.Name+" issue",
				"/api/v2/issues/"+c.Issue+"/references?relation="+relation, true, false, relation == "linked_from")
		}
	}
	return reads
}

// RequireParents requires each node of the read's subject in answer, a normalized answer of server on
// the database of w, to hold the parent Parent states for its reader, with no version, and an answer
// that lists the subject to hold it.
func (w *UnversionedParentWorld) RequireParents(t testing.TB, server string, read UnversionedParentRead, answer []byte) {
	t.Helper()
	want := read.Case.Parent(read.Login, read.Alone)
	w.subjects(t, server, read, answer, func(held UnversionedParent) UnversionedParent {
		if held != want {
			t.Errorf("%s: %s gives the subject the parent %+v, want %+v", read.Name, server, held, want)
		}
		return held
	})
}

// OrderBaselineParents answers answer, a normalized answer of a server that states no order between
// two documents that held one address, with the parent of the read's subject as BaselineParent
// states it. It logs each parent the server sent, and one its lookup does not reach fails, unless
// the server looks up only what the reader may read and answers as Parent states.
func (w *UnversionedParentWorld) OrderBaselineParents(t testing.TB, server string, read UnversionedParentRead, answer []byte) []byte {
	t.Helper()
	want, eligible := read.Case.BaselineParent(read.Alone)
	return w.subjects(t, server, read, answer, func(held UnversionedParent) UnversionedParent {
		t.Logf("%s: %s sent the parent %+v; ordered, it is %+v", read.Name, server, held, want)
		if !slices.Contains(eligible, held) && held != read.Case.Parent(read.Login, read.Alone) {
			t.Errorf("%s: %s gives the subject the parent %+v, none of %+v its lookup reaches", read.Name, server, held, eligible)
		}
		return want
	})
}

// RequireUnversionedOutcome requires the parents the baseline gives the subject of read, on the seed
// and without the second reader's rows, to differ as the case's outcome says, or not at all where
// the read looks the subject up alone.
func RequireUnversionedOutcome(t testing.TB, read UnversionedParentRead, full, without UnversionedParentCase) {
	t.Helper()
	fromFull, _ := full.BaselineParent(read.Alone)
	fromWithout, _ := without.BaselineParent(read.Alone)
	want := map[string][2]UnversionedParent{
		UnversionedAppearing:    {{}, full.moved},
		UnversionedDisappearing: {full.moved, {}},
		UnversionedChanged:      {full.standing, full.moved},
		UnversionedReverse:      {full.standing, full.standing},
	}[full.Outcome]
	if read.Alone {
		want = [2]UnversionedParent{full.moved, full.moved}
	}
	if got := [2]UnversionedParent{fromFull, fromWithout}; got != want {
		t.Errorf("%s: the baseline's parents are %+v on the seed and without the second reader's rows, want %+v", read.Name, got, want)
	}
}

func (w *UnversionedParentWorld) subjects(t testing.TB, server string, read UnversionedParentRead, answer []byte, each func(UnversionedParent) UnversionedParent) []byte {
	t.Helper()
	status, body, _ := bytes.Cut(answer, []byte(" "))
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		t.Errorf("%s: %s answers no JSON: %s", read.Name, server, answer)
		return answer
	}
	id, count := w.normalizeText(read.Case.Subject, w.labels()), 0
	var walk func(value any)
	walk = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			if value["id"] == id && value["project"] != nil {
				count++
				if version, held := value["parent_version"]; held && version != nil {
					t.Errorf("%s: %s gives the subject the parent version %v, want none", read.Name, server, version)
				}
				var held UnversionedParent
				if parent, ok := value["parent"].(map[string]any); ok {
					held.ID, _ = parent["id"].(string)
					held.Ref, _ = parent["ref"].(string)
				}
				if left := each(held); left != held {
					value["parent"] = map[string]any{"kind": refs.BlockNodeKind, "id": left.ID, "ref": left.Ref}
				}
			}
			for _, member := range value {
				walk(member)
			}
		case []any:
			for _, member := range value {
				walk(member)
			}
		}
	}
	walk(decoded)
	if read.listed && count == 0 {
		t.Errorf("%s: %s answers no node of the case's subject: %s", read.Name, server, answer)
	}
	encoded, err := json.Marshal(decoded)
	if err != nil {
		t.Fatalf("encode the answer to %s: %v", read.Name, err)
	}
	return slices.Concat(status, []byte(" "), encoded)
}
