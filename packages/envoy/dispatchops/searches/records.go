package searches

import (
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
)

// RealCallerClientPrefixes are the starts of the clients whose searches count as a real caller's.
var RealCallerClientPrefixes = []string{"dispatch/", "pi-envoy/", "claude-envoy/", "codex-envoy/", "Bun/"}

// RecordsWindowMax is the longest window that one read of the search records takes.
const RecordsWindowMax = 24 * time.Hour

// RecordText describes one record of the list, who may see it, and the filters of the list.
var RecordText = "Each item names the search's id (the " +
	"search_id its answer carried, if it answered), searched_at, source, the caller recorded for the search " +
	"(caller_kind and caller_id; a broker token keeps its writer even when its access line names " +
	"its proved session, and the caller of a Legion daemon's own token is its session), its client (the User-Agent, and for an answerer search the asking " +
	"request's), the words (their first " + strconv.Itoa(contracts.SearchQueryMax) + " UTF-16 units) and " +
	"words_cut (true where the search's words were longer), the filters it narrowed by, keywords_only, " +
	"page_limit and page_offset, total " +
	"(null where it failed), broadened (true where no item the search kept met the conditions its " +
	"words write, a phrase, an OR or an exclusion, and it found items when it read those words again " +
	"with none, as its answer's query.broadened says), the shape of its statement, fallback_reason (no_embedder, " +
	"embed_timeout, embed_cancelled or embed_failed, the four ways it had no query embedding, or " +
	"meaning_timeout, its meaning statement ended at its bound and the one keyword read after it ran, " +
	"whether that read found hits or none, and at a past time also where the ranking of its words ended at that " +
	"bound, whatever its embedding did; null where its meaning half did not fall back). A search canceled " +
	"while embedding has status canceled, no answer and fallback_reason embed_cancelled, or meaning_timeout where " +
	"the ranking of its words had ended at that bound before. degraded is the " +
	"mark of the page it found: embedder_unavailable, meaning_timeout, indexes_building or meaning_partial, kept where a " +
	"later read of the search failed; null where it found no page or its page carried none. degraded_cause is the mark's cause: " +
	"beside meaning_partial, graph_missing, graph_cold, reach_failed, graph_held or filter_budget, the first in that order " +
	"where its meaning half met several; beside embedder_unavailable, slots_busy where every meaning slot is held, otherwise " +
	"the fallback_reason no_embedder, embed_timeout, embed_cancelled or embed_failed; null for any other mark and where it carried none. The vector " +
	"set its meaning statement read (embedder and text_version, both null where it read none or fell " +
	"back), each step that ran {name, us, outcome}, the bm25_read step with path besides (one-wide, " +
	"the one keyword list read from the index over every kind, one-narrow, made of each kind's best " +
	strconv.Itoa(contracts.SearchKindDepth) + " in the kind's own index, or one-author, as one-narrow but from the items of the author the search " +
	"names for each kind of which at most " + strconv.Itoa(searchkit.SearchKeywordListMatches) + " match, each row of the list by its exact score; where the " +
	"server keeps a list for each kind, wide, each kind's keyword candidates read from the index over every kind and scored by that scan, the first " +
	strconv.Itoa(searchkit.SearchBM25RescoreDepth) + " of each kind in its order again from their text, narrow, " +
	"read from each kind's own index and scored from their text, or by that scan while the index over every " +
	"kind is missing, author, read from the items of the author the search names for each kind of which at most " +
	strconv.Itoa(contracts.SearchKindDepth) + " match, and as narrow for any other, or builtin, matched in the text index over " +
	"every kind and ordered by how many of the " +
	"query's words each holds, then Postgres's own rank, then the newest, where the database does not hold " +
	"pg_textsearch; absent where the read failed before it chose one, and in a record an older build " +
	"stored); the embed step holds calls besides (each HTTP call its query embedding sent to the " +
	"model service, in the order they began, as deployment, us, outcome, taken, idle_us, and headers " +
	"and other_headers where an answer came; absent for an embedder other than Azure's and in a " +
	"record an older build stored); a cold_dropped step, its outcome timed_out, holds dropped {count, sample}, " +
	"the full number of meaning items dropped before their walk because the cold budget ended, and at most " +
	strconv.Itoa(searchkit.SearchRecordProjectKeys) + " pairs [kind, project] sampled from those items; a filtered_pass step, " +
	"one for each of documents and comments whose count pass ended in a search filtered by status, author or a written time that " +
	"held the process's extended-budget place, and one for a list that a search with one of these filters, holding that place or not, made first of the issues, asks or messages " +
	"that the filter keeps (of its lists the one whose outcome comes last in the order below, or the slowest where they ended alike), holds path besides (document, comment, issue, ask or message), its us the time of the pass or list, " +
	"and its outcome ok (a complete count or list), " +
	"row_bound (it read past its row bound), timed_out (its time bound ended it) or indexes_missing (one of its indexes was not " +
	"valid, ready and live). " +
	"Each search also holds statement_count (its separate capped keyword count at the present, run after the page, timed_out where the search answered without it, absent where the scan of bm25_read counted the matches), " +
	"statement_page (the page query and the reads that draw its hits), and, where a meaning search joins a vector queue, " +
	"statement_round_1 (its remaining wait for the reach read, walks and exact reads until the merge), " +
	"statement_slowest_walk and statement_slowest_exact (the slowest single read of each, exact reads after a short walk " +
	"and by counted codes and a filter's lists of issues, asks and messages included), then statement_round_2 (from the merge through the candidate statements until it leaves the queue). " +
	"These times use us, microseconds. A search by an author counts before its keyword read, so its count's time is in bm25_read " +
	"and it holds no statement_count; where an index that this needs is missing, it counts after the read, as any other search does. " +
	"Both slowest steps always appear for a joined queue, zero where none ran, " +
	"with no kind, project or item count. They hold full item wall times, including settings and any rollback, not sums over connections, " +
	"and can overlap the other steps. The two round times start no earlier than conn 0's join after its keyword read and embedding wait; " +
	"where helpers already merged, round 1 is zero. Count, rounds and page do not overlap; their sum is at most statement, " +
	"which stays the whole time less bm25_read, words_read, second_connection and embed_wait. Add neither the parts nor the maxima to statement. " +
	"A count within a page query is not timed separately. A keyword-only or built-in search has the same page step, " +
	"and the same count step where it sent a count, but no rounds. A keyword fallback's own bm25_read, statement_count and statement_page are stored after the failed statement " +
	"and before keyword_fallback; these are part of its time, so do not sum them into total_us. " +
	"A meaning search with a vector queue also holds statement_helpers, stored once its helper connections are given back: its " +
	"helpers {asked, opened} are how many helper connections it asked the pool for and how many opened a transaction, and its us " +
	"is the sum of the time those that opened were held, which can pass the search's own time. It is there when the search fails " +
	"too, and names no kind and no project. statement_round_1 leaves out what the helpers do before the join. " +
	"Completed steps are appended as they end, except embed, whose place is reserved at its start; total_us, " +
	"embed_us (the time " +
	"of the query embedding it waited for, null where none ran or where it ended before collecting it; a " +
	"search embeds beside its bm25_read step, or at a past time beside its words_read step, so the two " +
	"overlap, and its embed_wait step is how long it then waited for the embedding; words_read ranks the " +
	"texts by the query's words, and a search at a past time has it where it runs by meaning, names no " +
	"status, author or start time, and holds a word to rank by; second_connection is how long such a " +
	"search took to get a second connection to share its reads with, timed_out where none was free at once " +
	"and failed where its transaction did not open, and the search then reads on one; where it got one, " +
	"words_read ranks every text but the documents: one of the two connections ranks those beside the " +
	"other steps, and the statement step holds the rest of that time and a failure of that ranking), " +
	"less_embed_us (total_us less the time it waited for its embedding: its embed_wait step where it has " +
	"one, embed_us otherwise), status (ok, failed, timed_out or " +
	"canceled), http_status (the status the route answered, 499 where the request's access-log line names " +
	"499, a failure that was its client's own close, null for an answerer search), pipeline_version, " +
	"real_caller, its results by rank (each result's 1-based place " +
	"in the answer's results plus its offset), and the hits a person opened from it, oldest first, each " +
	"with its rank and opened_at. A result or an opened hit the caller may see - its node resolves for " +
	"the caller and the caller sees its project - names its kind, id, ref (its dispatch:// address), " +
	"owner {project, issue_key} and title; any other, and one gone since the search, a post its author " +
	"deleted among them, names its rank alone. A record is listed, and counted in total, only where the " +
	"caller may see it as it may see every other record: a record whose filters name projects only to a " +
	"caller who sees each of them, and one whose search named more projects than the record keeps only to a " +
	"caller who sees every project; a record that names none - a search from the page of a project or an " +
	"issue keeps only the project of a number, and names none - only to a caller who sees that project " +
	"where it keeps one, and only to a caller that is not a restricted member where it keeps none, and, " +
	"once any project is private, only to the one who made it or to a caller who sees every " +
	"project; and the record of a search of issues that answered a key directly (shape " + searchkit.SearchShapeIssueKey +
	") only to a caller who may see a project the key can name and " +
	"from whom no other project the key can name is hidden. Such a record's project_count counts, " +
	"beside the projects the search named, each project the key can name that projects does not list; " +
	"these are not projects the record leaves out. Among the records that name no project, those " +
	"that a person or any of their credentials made are that person's only at their own sign-in. Every " +
	"other caller, an agent or a personal token, counts as the one who made only those its own session " +
	"searched, not those of another session of its person; for a delegated token, with which a daemon " +
	"sends a request for a session, that is the session, not the daemon's. A record that holds no session, as each " +
	"one that an earlier release stored, is such a caller's own only where the record's caller is its own " +
	"session. A limited member reads only its own records, those of its person (a browser, a personal token, " +
	"or a broker token acting for that person) or of its own session. An open viewer reads other people's " +
	"records within these rules and reads a session's records where the viewer may see the session; " +
	"once any project is private, a record of another session only where the viewer also sees the project that the session " +
	"was recorded in when the record was stored, or sees every project where the session was not recorded by then; " +
	"a listed record shows its words, filters, caller and client. real_caller is true for a search of the answerer, of a person " +
	"(caller_kind user) or of a client that starts with " + strings.Join(RealCallerClientPrefixes, ", ") +
	", and real_callers=true keeps those alone. caller_kind, client_prefix (the start of the client, " +
	"compared as written), source, keywords_only, fallback_reason (none keeps the searches that did not " +
	"fall back) and status each keep the records they name."

type SearchRecordRead struct {
	ID              string                        `json:"id"`
	SearchedAt      time.Time                     `json:"searched_at"`
	Source          string                        `json:"source"`
	CallerKind      string                        `json:"caller_kind"`
	CallerID        string                        `json:"caller_id"`
	Client          string                        `json:"client"`
	Words           string                        `json:"words"`
	WordsCut        bool                          `json:"words_cut"`
	Filters         searchkit.SearchRecordFilters `json:"filters"`
	KeywordsOnly    bool                          `json:"keywords_only"`
	PageLimit       int                           `json:"page_limit"`
	PageOffset      int                           `json:"page_offset"`
	Total           *int                          `json:"total"`
	Broadened       bool                          `json:"broadened"`
	Shape           string                        `json:"shape"`
	FallbackReason  *string                       `json:"fallback_reason"`
	Degraded        *string                       `json:"degraded"`
	DegradedCause   *string                       `json:"degraded_cause"`
	Embedder        *string                       `json:"embedder"`
	TextVersion     *int                          `json:"text_version"`
	Steps           []searchkit.SearchStep        `json:"steps"`
	TotalUS         int64                         `json:"total_us"`
	EmbedUS         *int64                        `json:"embed_us"`
	LessEmbedUS     int64                         `json:"less_embed_us"`
	Status          string                        `json:"status"`
	HTTPStatus      *int                          `json:"http_status"`
	PipelineVersion string                        `json:"pipeline_version"`
	RealCaller      bool                          `json:"real_caller"`
	Results         []SearchRecordResult          `json:"results"`
	OpenedHits      []SearchRecordOpening         `json:"opened_hits"`
}

type SearchRecordShown struct {
	Kind  string             `json:"kind,omitempty"`
	ID    string             `json:"id,omitempty"`
	Ref   string             `json:"ref,omitempty"`
	Owner *SearchRecordOwner `json:"owner,omitempty"`
	Title string             `json:"title,omitempty"`
}

type SearchRecordOwner struct {
	Project  string  `json:"project"`
	IssueKey *string `json:"issue_key"`
}

type SearchRecordResult struct {
	Rank int `json:"rank"`
	SearchRecordShown
}

type SearchRecordOpening struct {
	Rank     int       `json:"rank"`
	OpenedAt time.Time `json:"opened_at"`
	SearchRecordShown
}
