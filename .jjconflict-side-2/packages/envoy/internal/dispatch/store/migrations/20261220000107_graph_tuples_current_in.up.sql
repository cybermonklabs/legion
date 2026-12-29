-- pgmigrate:non-transactional
-- replaces: 20261220000107_graph_tuples_current_in.up.sql sha256:d98564ed51be234192712ec8995d1d1671c49f4f8a9e23b4b182abb4c954b955
-- 20261220000107_graph_tuples_current_in.up.sql
--
-- The in-direction index of the tuple log for the graph's edge read (dispatch://INFRA-7284, the
-- architect's decisions D19 and D21): the mirror of graph_tuples_current (20261109013400), keyed
-- on the far end and then the near end, over the tuples the two tuple arms of graph_edges can
-- answer into a node the graph resolves. The edge read (refs' readEdgeRows, behind refs.Edges and
-- refs.ReferencedBy) reads the edges into one node from graph_edges by to_kind and to_id, and each
-- of the view's tuple arms (the tuple arm and the arm of a lens's findings; 20261222162113, the
-- view's last restatement, keeps both arms' tests of kinds from 20261218043224 word for word)
-- picks the newest tuple of each relation by
-- `distinct on (to_kind, to_id, kind, from_kind, from_id) ... order by` those five columns and
-- `seq desc`, over the tuples whose `to_kind <> 'value'` and whose from_kind and kind it renders.
-- graph_tuples_as_of_in, the one index that led with the far end, keys
-- (to_kind, to_id, kind, at desc, seq desc): it reaches the node's inbound tuples and no further,
-- so each arm read each of those rows from the table and sorted them before it could pick.
--
-- The key is the arms' own order, so the read walks the node's range of the index with the newest
-- tuple of each relation first and sorts nothing, and the three columns the arms answer beside
-- the key (at, legacy_source_seq, asserted) are included, so it reads no row of the table where
-- the visibility map vouches for the page.
--
-- The predicate is a list of node kinds and the arms' own tests of kinds, word for word. The
-- planner proves it for a read into a node whose kind it writes as a literal, through either arm:
-- the tuple arm's test of kinds is the predicate's first seven alternatives, and the findings
-- arm's is its eighth, and the planner proves an OR from a clause that equals one of its
-- alternatives, under the generic plan a cached statement settles on as well as under a custom
-- plan. So each alternative is the view's text: a migration that restates either arm's test of
-- kinds leaves the predicate unproven for every edge read through that arm, which then reads
-- graph_tuples_as_of_in and sorts. api's
-- TestTheEdgeReadIntoANodeOfEveryKindReadsTheTupleLogThroughItsInDirectionIndex holds the in read of
-- a node of every kind the graph resolves to a scan of this index, under each plan-cache mode, and
-- fails then. A read that names none of the arms' tests, as graphstore's CurrentIn and AsOfIn read
-- every kind into one node and name no from_kind, cannot prove it, and keeps
-- graph_tuples_as_of_in, which tests AsOfIn's cut in the index (graphstore's
-- TestEveryCurrentStoreReadRunsThroughTheTupleIndexes).
--
-- `to_kind in (...)` names every kind of node the graph resolves (refs' nodeKinds: the kinds of
-- its registry that carry a loader), sorted. It stands in place of the arms' `to_kind <> 'value'`,
-- which follows from it: no value is in the list, so no value reaches a key that holds to_id (a
-- value has no length bound, 20261109013400). readEdgeRows writes the kind of the node it reads
-- into its statement as a literal and binds only the node's id (its doc comment says why), so the
-- planner proves this list as well for the in read of a node of any kind in it. A read that
-- states `to_kind <> 'value'` alone, or that binds the far end's kind, cannot. That is what the
-- list is for: heldDocumentBlocks' read of the links each block of a held document states is
-- keyed on the near end and names `from_kind = 'block'` and `to_kind <> 'value'`, which proves a
-- block's alternative, and this index holds every column it answers, so under thin statistics the
-- planner read an earlier form of this index by neither of its leading columns: 4,855 index
-- searches and 15,749 buffers for 1,000 blocks, where graph_tuples_as_of_out takes 1,000 and
-- 11,000 (refs' TestTheHeldDocumentReadProbesEachMembersNodeOnce).
--
-- So the index leaves out each tuple neither arm reads a row of, which pays no write of it: a
-- block's part_of into the block or the document that holds it, and a comment's or an ask's tuple
-- of a kind no alternative names, a comment's authored_by and delivered_to and an ask's
-- authored_by, part_of, answered_by and decided_by among them. Each tuple an arm reads into a node
-- of a listed kind pays one more index write: the cost 20261109013400 names when it leaves an
-- index keyed on the far end and then the near end out. A kind added to the list, or an arm whose
-- test changes, needs an index of a new name, built by a migration of its own, and a separate
-- migration that drops this one: `create index concurrently if not exists` keeps an index of this
-- name as it stands, so a migration that built this name again with another predicate would
-- change nothing on a database this one has run on.
--
-- Measured with an earlier predicate that held the tuple arm's tests before the store's class of
-- tuples, on plant 2, a restored copy that holds about a fifth of production's tuples
-- (dispatch://INFRA-7284/comment/f5045d40-0c22-4773-ba4b-e3d7b550b3de), the index took the cold
-- p95 of the edge read into a document from 242-320 ms to 85.5 ms and of the one into an issue
-- from 77-79 ms to 49.3 ms, and a batch of 10,000 new block mentions wrote 7.2 WAL records a tuple
-- with it against 6.1 without it (dispatch://INFRA-7284/comment/0c75e2a1-b92a-424a-89e3-075275079c07).
--
-- It is built `concurrently`, outside the runner's transaction, because graph_tuples is written
-- by every write that states a node or an edge (store/README.md, "An index on a large table can be
-- built concurrently"). A plain build holds SHARE on it for one read of the table, which blocks
-- every one of those writes until it ends. A concurrent build takes SHARE UPDATE EXCLUSIVE, which
-- no ordinary read or write waits on, at the cost of two passes over the table and a wait for the
-- transactions already open. A failed build leaves an INVALID index of this name on graph_tuples,
-- which the runner drops with DROP INDEX CONCURRENTLY and builds again on its next attempt or boot.
--
-- It builds at boot, before the process listens, as 20261215080457 and its four siblings do:
-- openDatabase (cmd/dispatch/startup_database.go) runs every migration before the server starts,
-- inside the app's startup allowance of 30 minutes, and the runner sets no statement timeout for a
-- concurrent build (store/README.md). graph_tuples held 70,783,377 rows on 2026-12-18, and no
-- build of this predicate was timed at production's size. To keep that work off the boot, an
-- operator builds the index before the deploy, running this file's
-- `create index concurrently if not exists graph_tuples_current_in …` statement by hand, outside a
-- transaction, against the production database, and then checks that
-- `select indisvalid from pg_index where indexrelid = 'graph_tuples_current_in'::regclass` answers
-- true; the `if not exists` then finds a valid index of its name on graph_tuples, builds nothing,
-- and records its version. A hand build that fails or is stopped leaves the index INVALID, which
-- the runner would drop and build again at boot, so the operator drops it with the .down.sql's
-- statement, which drops it `concurrently`, and runs the build again before the deploy.
create index concurrently if not exists graph_tuples_current_in on graph_tuples (to_kind, to_id, kind, from_kind, from_id, seq desc)
    include (at, legacy_source_seq, asserted)
    where to_kind in ('artifact', 'ask', 'ask_block', 'block', 'comment', 'comment_block', 'component', 'constraint',
                      'interaction', 'issue', 'lens', 'lens_block', 'lens_kind', 'message', 'message_block', 'page',
                      'person', 'result', 'risk', 'role', 'session')
      and ((not (from_kind = 'block' and from_id like 'lens/%')
            and (kind in ('changed_by_run', 'has_kind', 'triggered_by', 'constrained_by', 'prevented_by')
                 or (kind in ('part_of', 'authored_by')
                     and from_kind in ('interaction', 'lens', 'risk', 'constraint'))))
           or (from_kind = 'block' and kind = 'in_document')
           or (from_kind = 'block' and kind <> 'part_of')
           or (from_kind = 'comment' and kind in ('anchored_to', 'owned_by'))
           or (from_kind = 'ask' and kind in ('anchored_to', 'owned_by'))
           or (from_kind = 'ask' and kind = 'followed_by')
           or (from_kind = 'ask' and kind = 'shaped')
           or (from_kind = 'block' and from_id like 'lens/%'
               and kind in ('part_of', 'authored_by', 'changed_by_run', 'has_kind', 'triggered_by', 'constrained_by', 'prevented_by')));
