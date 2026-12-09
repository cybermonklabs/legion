/**
 * Part N's words for the new issue page. `page-words-parts.ts` joins them into `page-words.ts`.
 *
 * - `add` holds the part's new keys for the tables of `page-words.ts`. Key them by the table's
 *   name, and nest them as the table is: `add: { CONTROL_LABELS: { load_older: "Load older" } }`.
 * - A table of the part's own is a named export of this file. Make it with `freeze` from
 *   `./page-structure`. List it in `unasked` if the page draws it on load, or in `answers` if
 *   the page draws it only after an act of the reader. `page-words.ts` exports it again.
 * - Put a new key for a table of this file in this file, from any pull request.
 * - Import nothing from `page-words.ts`, not even a type. Import only the type `PartWords` from
 *   `./page-words-parts`, and values from `./page-structure`. A value import from
 *   `page-words.ts` or `./page-words-parts` makes an import cycle.
 */
import { freeze } from "./page-structure";
import type { PartWords } from "./page-words-parts";

/**
 * What a view says while a read it needs is out, which a view opened by its address draws on
 * load (part N's R19, `view-loading-line.tsx`): "Loading the statements and the results…". The
 * line is `loading`, then the words of each read still out in the view's own order, as the view
 * names them here, one key per view, joined by commas and the last by `and`. Each read is named
 * as the line that says it failed names it (`STATE_LINES`), without "Could not load", but the
 * decisions, whose failed line says "this issue's decisions" and which a loading line calls "the
 * decisions".
 */
export const VIEW_LOADING_LINES = freeze({
  and: "and",
  loading: "Loading",
  /** The Decisions view's two reads, the decisions and the asks (`decisions-entries.ts`). */
  decisions: {
    asks: "the questions",
    "issue-decisions": "the decisions",
  },
  /** The Plan view's two reads, the plan document's blocks and the spec's (`view-plan.tsx`). */
  plan: {
    plan: "the plan",
    statements: "the spec",
  },
  /** The Spec view's reads: coverage and the spec's blocks, results and the Verification
   *  document's blocks, then decisions and asks (`SpecFilterBody.tsx`). */
  spec: {
    asks: "the questions",
    checks: "the verification document",
    coverage: "which checks serve each statement",
    decisions: "the decisions",
    results: "the results",
    statements: "the statements",
  },
  /** Threads' reads, its rows and its marks, named as one (`threads/ThreadList.tsx`). */
  threads: {
    threads: "the threads",
  },
  /** The Verification view's three reads (`view-verification.tsx`). */
  verification: {
    blocks: "the verification document",
    coverage: "which checks serve each statement",
    results: "the checks' results",
  },
} as const);

/**
 * How the issue's pull request stands, in the page's own words, drawn on the header's pull
 * request link beside its number (part N's R22, `PullRequestLink.tsx`): one word per state
 * `IssueDetails.pull_request.state` carries (`open`, `merged`, `closed`).
 */
export const PULL_REQUEST_STATE_WORDS = freeze({
  closed: "Closed",
  merged: "Merged",
  open: "Open",
} as const);

/**
 * The words of what the issue's documents reference, drawn open beside an opened document (part
 * N's R2, `IssueReferenceClosure.tsx`): the name of its region, which its heading draws too,
 * before the count of its entries; the word before an owner that is an agent, before the agent's
 * name; how far each entry is from the issue's own documents, "referenced directly" where one of
 * them references it and "references away" after the number of references followed to reach it;
 * and the line under the list where the read stopped before reaching every reference.
 */
export const REFERENCE_CLOSURE_WORDS = freeze({
  region: "References",
  agent: "agent",
  directly: "referenced directly",
  away: "references away",
  truncated: "more references beyond 8 hops",
} as const);

/**
 * The words the new issue page draws in a typed block's header (part N's R9, R12, spec version
 * 131, `OpenedDocument.tsx` and `StagedDocument.tsx`), in place of the schema's tokens: each
 * kind's eyebrow and each attribute's label, in sentence case. `plan_task` reads "Task" rather
 * than "Plan task", and every other kind reads its word of `NODE_TYPE_NAMES` in sentence case;
 * every attribute reads its label of `BLOCK_ATTRIBUTE_LABELS` in sentence case.
 */
export const TYPED_BLOCK_WORDS = freeze({
  attributes: {
    answer: "Answer",
    answered_at: "Answered at",
    answered_by: "Answered by",
    ci_check: "CI check",
    ci_repo: "CI repository",
    copied_from: "Copied from",
    copied_from_document: "Copied from document",
    decided_by: "Decided by",
    from_ask: "From question",
    invalid: "Problem",
    kind: "Kind",
    kept_by: "Kept by",
    kept_text_sum: "Sum of the kept words",
    merges: "Merges",
    model: "Model",
    multiple: "More than one answer",
    needs: "Needs",
    negative_control: "Negative control",
    owner: "Task owner",
    parent: "Stands under",
    program: "Program",
    replaced: "Replaced",
    run: "Run",
    selected: "Selected",
    serves: "Serves",
    shaped: "Shaped",
    state: "State",
    steps: "Steps",
    subject: "Subject",
    surface: "Surface",
    title: "Title",
    type: "Type",
    uncertainty: "Uncertainty",
    uncertainty_reason: "Why unsure",
    urgency: "Urgency",
    when: "When",
  },
  types: {
    ask: "Question",
    callout: "Note",
    check: "Check",
    decision: "Decision",
    plan_role: "Plan role",
    plan_task: "Task",
    reading: "Reading",
    requirement: "Statement",
  },
} as const);

/**
 * The words of the new issue page's list of the items an address's id written short names (part
 * N's R6, R9, `ItemMatches.tsx`), which today's list draws (`issue/ItemMatchList.tsx`): its
 * heading (`matched`, a key no stored text of Dispatch's API has, so `refs/surface-lists.test.ts`
 * reads it as the page's word); the words of the line under it before the count and before the
 * issue's key, which stand after the id (`<id> names 2 items on CORE-1`); and the noun of each
 * kind of item the list names, which is today's list's `candidateNoun`. They say what the address
 * names, so `unasked` lists them. The list draws none of today's list's other words
 * (`ItemMatches.tsx` says why).
 */
export const ITEM_MATCH_WORDS = freeze({
  matched: "Several items match that link",
  line: { before_count: " names ", before_key: " items on " },
  kinds: {
    artifact: "Document",
    ask: "Ask",
    block: "Block",
    comment: "Comment",
    message: "Message",
  },
} as const);

export default {
  add: {
    EMPTY_STATE_LINES: {
      /** What a document's own address says where the issue holds no document or file at that
       *  address (part N's R2): never the slug the address wrote, and never the old tab's word. */
      document_missing: "This issue holds no document at this address.",
      /** What Documents' list says where the issue holds no document and no file (part N's R2,
       *  R4), as every other control of the view row says where it draws nothing. */
      documents: "This issue has no documents yet.",
    },
    ANSWER_LINES: {
      /** What the opened document's comparison of two versions says while it reads their text,
       *  which the reader asked for, when it could not, and of two files that hold the same bytes
       *  (part N's R2): today's comparison's words. */
      versions_loading: "Loading versions to compare…",
      versions_unreadable: "Could not load versions to compare.",
      versions_same: "The two versions are the same.",
      /** What Documents' list's Remove says while its removal is out, which today's control draws
       *  (`DocumentWayBack.tsx`) and the list marks as the page's own words (part N's R9). */
      saving_remove: "Removing…",
      /** What the version control's picker beside the views says where the words typed in its
       *  text box match no version's number, name or day (part N's R3). */
      versions_unmatched: "No version matches these words.",
    },
    CONTROL_LABELS: {
      /** What the list of keys says of `t e`, which opens `/steps`, Details at the issue's steps
       *  where today's page has its Steps tab (part N's R6, `useIssueKeymap.ts`). */
      open_steps: "Open the issue's steps in Details",
      /** What the list of keys says of `t a`, which opens Documents' list at `/documents` with
       *  the focus on its first row, where today's page has its Artifacts tab (part N's R4,
       *  `useIssueKeymap.ts`). */
      open_documents: "Open the issue's documents",
      /** The opened document's way back to Documents' list, in its head (part N's R2): it opens
       *  the list at `/issues/<key>/documents` with the focus on the document's row. */
      back_to_documents: "Back to Documents",
      /** What the list of keys says of Escape on an opened document, which closes it: back to
       *  Documents' list, or to the row that holds the chip that opened it (part N's R1). */
      close_opened_document: "Close the document",
      /** What the list of keys says of Escape on Documents' list, which returns to the control
       *  the reader opened it from, or to Conversation (part N's R1, R2). */
      leave_documents: "Leave Documents",
      /** The opened document's comparison of any two versions under its editor or picture (part
       *  N's R2), today's comparison's words: its heading, the name its region takes before the
       *  document's own name ("Compare versions for notes.md"), the press that opens it and
       *  closes it, and its two pickers, "From" and "To", each named after the document as well
       *  ("Compare notes.md from"). */
      compare_versions: "Compare versions",
      compare_versions_for: "Compare versions for",
      show_comparison: "Show comparison",
      hide_comparison: "Hide comparison",
      compare: "Compare",
      compare_from: "From",
      compare_to: "To",
      /** The version control's picker row for the document as it stands, with no version pinned. */
      current_version: "Current version",
      /** The text box of the version control's picker beside the views, which narrows its
       *  versions by number, name or day (part N's R3): its name, and the words it shows empty. */
      search_versions: "Search versions",
      /** The view row's control at its end from 1280 px that holds the controls that do not fit,
       *  which its menu draws each with its count and its words (part N's R4, root R2's rule). */
      more: "More",
      /** The opened document's two controls in its head, which today's controls draw
       *  (`DocumentWayBack.tsx`) and the opened document marks as the page's own words (part N's
       *  R9): the one that corrects its title, and the one that removes it. */
      correct_title: "Correct title",
      remove_document: "Remove",
    },
    FILE_WORDS: {
      /** What the head of a document or file opened in place of the outline says of the version it
       *  shows, before that version's number, its author and its day: "version 3 · alice · 5 Nov"
       *  (part N's R2). */
      version: "version",
      /** The opened document's list of its versions (part N's R2): its heading, and the name its
       *  region takes before the document's own name, "Versions for notes.md". */
      versions: "Versions",
      versions_for: "Versions for",
    },
    GLYPH_TOKENS: {
      /** The shape a decision the model marks unsure draws beside the word
       *  `CONTROL_LABELS.unsure` (R9, `NodeGlyph.tsx`'s `UnsureMark`), which `glyphNames` names
       *  it by. It is no state of the decision: one that waits for review and is unsure draws
       *  both shapes. */
      unsure: "decision-unsure",
    },
  },
  unasked: [
    VIEW_LOADING_LINES,
    PULL_REQUEST_STATE_WORDS,
    REFERENCE_CLOSURE_WORDS,
    TYPED_BLOCK_WORDS,
    ITEM_MATCH_WORDS,
  ],
  answers: [],
} as const satisfies PartWords;
