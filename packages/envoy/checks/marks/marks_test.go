package marks

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const marksDir = "internal/dispatch/marks/"

var written = []string{"user_threads", "user_agents", "user_issue_state", "user_document_reads"}

const (
	onlyAQuestionLacksAPart = "its rows are of comments on an issue or a document, and only a row of a question or of a conversation can lack a part"
	theInboxLeavesItOut     = "its rows are of a state of the Inbox, or of threads that a read of the Inbox chose"
	onlyAPartIsMuted        = "it asks for muted, which only a row with a part has"
	onlyConversations       = "it asks for agent_session_id, which only a row of a conversation has, and such a row holds no snooze"
	onlyAPartIsRead         = "it compares read_through, which a snooze alone lacks, and the project, which a conversation lacks"
	noRead                  = "it reads no row"
)

var usesWithoutAPart = map[string]string{
	"internal/dispatch/api/access/seen_target.go, unseenThreadsStatement":                 "it asks who sees the project of a row, also where the row holds a snooze alone",
	"internal/dispatch/api/core/conversationkit/thread_pages.go, commentThreadsWith":      onlyAQuestionLacksAPart,
	"internal/dispatch/api/core/sightkit/write_recipients.go, InboxRecipientVisibleQuery": onlyAPartIsMuted,
	"internal/dispatch/api/core/write_recipients.go, Server.addHumanWriteRecipients":      "it asks for replied_at, which only a row with a part has",
	"internal/dispatch/api/inbox/agent_states.go, unreadReplies":                          onlyConversations,
	"internal/dispatch/api/inbox/fold_read_replies.go, foldListedReplies":                 "it reads the row of the first post of a conversation, and such a row holds no snooze",
	"internal/dispatch/api/inbox/inbox_dismiss.go, inboxDismissCheckAgentRoots":           onlyConversations,
	"internal/dispatch/api/inbox/inbox_dismiss_handlers.go, inboxDismissSeenTakesReply":   noRead,
	"internal/dispatch/api/inbox/inbox_read.go, inboxReplyMatchQuery":                     theInboxLeavesItOut,
	"internal/dispatch/api/inbox/mark_reads.go, pagedMarksOf":                             onlyConversations,
	"internal/dispatch/api/inbox/replies.go, lockThreadRead":                              "the read of the thread before it asks for a part",
	"internal/dispatch/api/inbox/replies.go, myDismissedReachesQuery":                     "it asks for dismissed_at, which a snooze alone lacks, and for the project, which a conversation lacks",
	"internal/dispatch/api/inbox/replies.go, myRepliesPageRows":                           theInboxLeavesItOut,
	"internal/dispatch/api/inbox/route_api_v2_me_inbox+get.go, meInboxAtACut":             noRead,
	"internal/dispatch/asks/rows/select.go, SnoozedUnchecked":                             "it reads the snooze, which needs no part",
	"internal/dispatch/asof/absent.go, ReasonThreadMarks":                                 noRead,
	"internal/dispatch/inbox/inboxsql/agents.go, AgentDismissals":                         onlyConversations,
	"internal/dispatch/inbox/inboxsql/agents.go, endedAgentDismissals":                    "it asks for uncovered, which only a dismissed conversation has",
	"internal/dispatch/inbox/inboxsql/conversations.go, conversationMarks":                onlyConversations,
	"internal/dispatch/inbox/inboxsql/conversations.go, ConversationReads":                "it reads the row of the first post of a conversation, and such a row holds no snooze",
	"internal/dispatch/inbox/inboxsql/conversations.go, ReplyLeftOut":                     "it asks for uncovered, which only a dismissed conversation has",
	"internal/dispatch/inbox/inboxsql/threads.go, MyRepliesDismissed":                     onlyAPartIsMuted,
	"internal/dispatch/inbox/inboxsql/threads.go, myRepliesOwnerRows":                     "each state of the Inbox that is built on it asks for unread, replied_at or dismissed_at, which a snooze alone lacks, and for the project, which a conversation lacks",
	"internal/dispatch/inbox/statement.go, buildThreadParts":                              theInboxLeavesItOut,
	"internal/dispatch/inbox/statement.go, pageRowsJoined":                                theInboxLeavesItOut,
	"internal/dispatch/marks/conversations.go, DismissConversations":                      "it writes the row of a conversation, and such a row holds no snooze",
	"internal/dispatch/marks/conversations.go, ReadConversationsSQL":                      "it writes the row of a conversation, and such a row holds no snooze",
	"internal/dispatch/marks/conversations.go, RestoreConversations":                      onlyConversations,
	"internal/dispatch/marks/mutes.go, UnmuteThread":                                      onlyAPartIsMuted,
	"internal/dispatch/marks/snoozes.go, putAside":                                        "it writes a snooze, which needs no part",
	"internal/dispatch/marks/snoozes.go, takeBack":                                        "it ends a snooze, which needs no part",
	"internal/dispatch/marks/snoozes.go, takeBackAlone":                                   "it takes the rows that give no part",
	"internal/dispatch/marks/threads.go, DeleteThreadsOf":                                 "a document that goes takes each of its rows along",
	"internal/dispatch/marks/threads.go, EnrolSQL":                                        "it gives a part to a row that has none",
	"internal/dispatch/marks/threads.go, JoinThread":                                      onlyAQuestionLacksAPart,
	"internal/dispatch/marks/threads.go, ReadThread":                                      onlyAPartIsRead,
	"internal/dispatch/marks/threads.go, ReadThreads":                                     onlyAPartIsRead,
	"internal/dispatch/marks/threads.go, dismissOwnReply":                                 "it asks for replied_at, which only a row with a part has",
	"internal/dispatch/marks/threads.go, lockThreads":                                     theInboxLeavesItOut,
	"internal/dispatch/store/retired_indexes.go, retiredIndexes":                          noRead,
	"internal/dispatch/store/retired_indexes.go, userThreadsInProject":                    noRead,
	"internal/dispatch/store/row_security_classes.go, RowSecurityClasses":                 noRead,
	"internal/dispatch/store/row_security_content.go, contentRelations":                   noRead,
	"internal/dispatch/store/row_security_content.go, init":                               noRead,
	"internal/dispatch/store/row_security_direct_posts.go, placeDirectPosts":              noRead,
	"internal/dispatch/workflowstore/people_notices.go, workflowNotices":                  "it asks for unread, which only a row with a part has",
}

var seedsAndTestSupport = []string{
	"cmd/dispatch-seed",
	"internal/dispatch/api/apitest",
	"internal/dispatch/store/storetest",
}

var (
	writeOfATable = regexp.MustCompile(`(?i)\b(?:(?:insert\s+into|merge\s+into|update|delete\s+from)\s+(?:only\s+)?|truncate\s(?:[^;]*?[\s,])?)(?:public\.)?"?(` +
		strings.Join(written, "|") + `)\b`)
	nameOfThreads = regexp.MustCompile(`\buser_threads\b`)
)

func TestOnlyMarksWritesItsTables(t *testing.T) {
	for _, text := range textsOfDispatch(t) {
		if table := text.writes(); table != "" && !strings.HasPrefix(text.place, marksDir) {
			t.Errorf("%s writes %s: give the write a function in internal/dispatch/marks, the only package that writes this table", text.place, table)
		}
	}
}

func TestEachReadOfThreadsAsksForAPart(t *testing.T) {
	found := map[string]bool{}
	for _, text := range textsOfDispatch(t) {
		if text.namesThreads() && !text.asksForAPart {
			found[text.place] = true
		}
	}
	for _, place := range slices.Sorted(maps.Keys(found)) {
		if usesWithoutAPart[place] == "" {
			t.Errorf("%s names user_threads without store.ProjectThreadPartSQL: a row there can hold a snooze alone or a conversation with an agent, which give its person no part in a thread of a project. Ask for a part, or list the place with the reason why it needs none", place)
		}
	}
	for _, place := range slices.Sorted(maps.Keys(usesWithoutAPart)) {
		if !found[place] {
			t.Errorf("%s does not name user_threads without store.ProjectThreadPartSQL any more: take it out of usesWithoutAPart", place)
		}
	}
}

const agentMarksEvent = "user_agent_state.updated"

var (
	oldMarks   = regexp.MustCompile(`\buser_(?:agent_(?:read|state|pin|(?:comment_)?thread_dismissed)|ask_snooze)\b`)
	stillNamed = map[string]string{
		"internal/dispatch/store/retired_indexes.go":                      "names an index that went with its table",
		"internal/dispatch/store/row_security_classes.go":                 "says whose rows the tables hold while they stand",
		"internal/dispatch/store/row_security_comment_acts_migrations.go": "says whose rows one of them held, for the file that gave it its keys",
		"internal/dispatch/store/row_security_content.go":                 "says whose rows the tables hold while they stand",
		"internal/dispatch/store/row_security_insert_pass.go":             "says which rows the keys of a new message pass over while the table stands",
		"internal/dispatch/store/row_security_migrations.go":              "says whose rows the tables held that a later file drops",
		"internal/dispatch/store/row_security_stamp.go":                   "says how a row of one gets its keys while the table stands",
		"internal/dispatch/store/storetest/agent_marks.go":                "compares them with user_agents",
		"internal/dispatch/store/storetest/snoozes.go":                    "compares it with user_threads",
	}
)

func TestTheProgramNamesNoOldTableOfMarks(t *testing.T) {
	if !namesOldMarks("delete from user_agent_pin") || !namesOldMarks("from user_agent_comment_thread_dismissed d") || namesOldMarks(`"`+agentMarksEvent+`"`) {
		t.Error("the check passes over a name of an old table, or takes the event for one")
	}
	named := map[string]bool{}
	if err := eachFileOfDispatch(func(name string, source []byte) error {
		if !namesOldMarks(string(source)) {
			return nil
		}
		named[name] = true
		if stillNamed[name] == "" {
			t.Errorf("%s names a table of marks that only an older build uses: take the mark from user_agents or user_threads", name)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, name := range slices.Sorted(maps.Keys(stillNamed)) {
		if !named[name] {
			t.Errorf("%s names none of these tables, so take it out of stillNamed", name)
		}
	}
}

var (
	nameOfIssueMarks   = regexp.MustCompile(`\buser_issue_state\b`)
	nameOfOldIssueMark = regexp.MustCompile(`\bdismissed\b`)
)

func TestTheProgramNamesNoDismissedItemsOfAnIssue(t *testing.T) {
	names := func(text text) bool {
		return nameOfIssueMarks.MatchString(text.words) && nameOfOldIssueMark.MatchString(text.words)
	}
	if !names(text{words: "select dismissed from user_issue_state"}) || names(text{words: "select pinned_items from user_issue_state"}) {
		t.Error("the check passes over the column of an older build, or takes another one for it")
	}
	for _, text := range textsOfDispatch(t) {
		if names(text) {
			t.Errorf("%s names user_issue_state.dismissed, which only an older build uses: take the pinned items from pinned_items", text.place)
		}
	}
}

func namesOldMarks(source string) bool {
	return oldMarks.MatchString(strings.ReplaceAll(source, agentMarksEvent, ""))
}

func TestTheScansFindAWriteAndAReadWithoutAPart(t *testing.T) {
	texts, err := textsOf("sample.go", []byte(`package sample

const table = "user_threads"

var joined = "insert into " + "user_issue_state (login) values ($1)"

var (
	first, second = "select 1", `+"`select 1\n\tfrom user_threads t where t.login = $1`"+`
)

func (s *Server) clear() { s.exec("delete from user_document_reads where login = $1") }

func wipe() { exec("truncate issues, user_agents") }

func part() string {
	return "select 1 from user_threads t where " + store.ProjectThreadPartSQL("t")
}

func named() string { return fmt.Sprintf("select 1 where %s", store.ProjectThreadPartSQL("user_threads")) }

func other() string { return "select user_threads_login($1) from user_threads_kept for update" }
`))
	if err != nil {
		t.Fatal(err)
	}
	writes, reads := map[string]string{}, []string{}
	for _, text := range texts {
		if table := text.writes(); table != "" {
			writes[text.place] = table
		}
		if text.namesThreads() && !text.asksForAPart {
			reads = append(reads, text.place)
		}
	}
	if want := map[string]string{"sample.go, joined": "user_issue_state", "sample.go, Server.clear": "user_document_reads", "sample.go, wipe": "user_agents"}; !maps.Equal(writes, want) {
		t.Errorf("the scan finds the writes %v: want %v", writes, want)
	}
	if want := []string{"sample.go, table", "sample.go, first, second"}; !slices.Equal(reads, want) {
		t.Errorf("the scan finds the reads %v: want %v", reads, want)
	}
}

type text struct {
	place, words string
	asksForAPart bool
}

func (text text) namesThreads() bool { return nameOfThreads.MatchString(text.words) }

func (text text) writes() string {
	if write := writeOfATable.FindStringSubmatch(text.words); write != nil {
		return write[1]
	}
	return ""
}

func textsOfDispatch(t *testing.T) []text {
	t.Helper()
	texts, err := readTextsOfDispatch()
	if err != nil {
		t.Fatal(err)
	}
	return texts
}

var readTextsOfDispatch = sync.OnceValues(func() ([]text, error) {
	var texts []text
	err := eachFileOfDispatch(func(name string, source []byte) error {
		if slices.ContainsFunc(seedsAndTestSupport, func(dir string) bool { return strings.HasPrefix(name, dir+"/") }) {
			return nil
		}
		found, err := textsOf(name, source)
		texts = append(texts, found...)
		return err
	})
	return texts, err
})

func eachFileOfDispatch(visit func(name string, source []byte) error) error {
	for root, below := range map[string]string{"../..": "", "../../../../dispatch/internal": "internal/dispatch"} {
		if err := filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() && entry.Name() == "node_modules" {
				return filepath.SkipDir
			}
			if entry.IsDir() || !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") {
				return nil
			}
			name, err := filepath.Rel(root, file)
			if err != nil {
				return err
			}
			source, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			return visit(path.Join(below, filepath.ToSlash(name)), source)
		}); err != nil {
			return fmt.Errorf("read the Go files of %s: %w", root, err)
		}
	}
	return nil
}

func textsOf(name string, source []byte) ([]text, error) {
	if !slices.ContainsFunc(written, func(table string) bool { return bytes.Contains(source, []byte(table)) }) {
		return nil, nil
	}
	file, err := parser.ParseFile(token.NewFileSet(), name, source, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var texts []text
	for _, declaration := range file.Decls {
		switch declaration := declaration.(type) {
		case *ast.FuncDecl:
			if declaration.Body != nil {
				texts = append(texts, textsWithin(name+", "+functionName(declaration), declaration.Body)...)
			}
		case *ast.GenDecl:
			for _, spec := range declaration.Specs {
				if spec, ok := spec.(*ast.ValueSpec); ok {
					names := make([]string, len(spec.Names))
					for index, name := range spec.Names {
						names[index] = name.Name
					}
					texts = append(texts, textsWithin(name+", "+strings.Join(names, ", "), spec)...)
				}
			}
		}
	}
	return texts, nil
}

func textsWithin(place string, within ast.Node) []text {
	var texts []text
	ast.Inspect(within, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.BinaryExpr:
			if node.Op != token.ADD {
				return true
			}
		case *ast.BasicLit:
			if node.Kind != token.STRING {
				return true
			}
		case *ast.CallExpr:
			return !isPartCall(node)
		default:
			return true
		}
		found := text{place: place}
		ast.Inspect(node, func(part ast.Node) bool {
			switch part := part.(type) {
			case *ast.CallExpr:
				found.asksForAPart = found.asksForAPart || isPartCall(part)
			case *ast.Ident:
				found.words += " … "
			case *ast.BasicLit:
				if words, err := strconv.Unquote(part.Value); err == nil && part.Kind == token.STRING {
					found.words += words
				}
			}
			return true
		})
		texts = append(texts, found)
		return false
	})
	return texts
}

func isPartCall(call *ast.CallExpr) bool {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	return ok && selector.Sel.Name == "ProjectThreadPartSQL"
}

func functionName(function *ast.FuncDecl) string {
	if function.Recv == nil {
		return function.Name.Name
	}
	receiver := function.Recv.List[0].Type
	if pointer, ok := receiver.(*ast.StarExpr); ok {
		receiver = pointer.X
	}
	if named, ok := receiver.(*ast.Ident); ok {
		return named.Name + "." + function.Name.Name
	}
	return function.Name.Name
}
