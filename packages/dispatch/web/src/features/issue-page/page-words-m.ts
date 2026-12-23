/**
 * Part M's words for the new issue page. `page-words-parts.ts` joins them into `page-words.ts`.
 *
 * - `add` holds the part's new keys for the tables of `page-words.ts`. Key them by the table's
 *   name, and nest them as the table is: `add: { CONTROL_LABELS: { load_older: "Load older" } }`.
 * - A table of the part's own is a named export of this file. Make it with `freeze` from
 *   `./page-structure`. List it in `unasked` if the page draws it on load, or in `answers` if
 *   the page draws it only after an act of the reader. `page-words.ts` exports it again.
 * - Put a new key for a table of this file in this file, from any pull request.
 * - Import only the type `PartWords` from `./page-words-parts`. Read values from
 *   `./page-structure` or `../issue/shared-page-words`, not from `./page-words.ts`
 *   or `./page-words-parts`, which would make a cycle.
 */
import {
  SHARED_ANSWER_LINES,
  SHARED_CONTROL_LABELS,
  SHARED_EMPTY_STATE_LINES,
  SHARED_STATE_LINES,
} from "../issue/shared-page-words";
import type { PartWords } from "./page-words-parts";

export default {
  add: {
    EMPTY_STATE_LINES: {
      /** What the list of who worked the issue, in Details' People section, says where nobody has
       *  (`IssueCollaboratorList.tsx`): the Collaborators tab's words. */
      no_collaborators: SHARED_EMPTY_STATE_LINES.no_collaborators,
    },
    STATE_LINES: {
      /** What the list of who worked the issue says where Legion's record of its agents could not
       *  be read, above the agents it lists without it (`IssueCollaboratorList.tsx`): the
       *  Collaborators tab's words. */
      legion_record_unreadable: SHARED_STATE_LINES.legion_record_unreadable,
      /** What Details' People section says where the issue's subscribed agents could not be read,
       *  which it reads on every load for their count (`details-more.tsx`): today's issue
       *  header's words, with Retry beside them. */
      subscribers_unreadable: "Subscribed agents unavailable — Envoy listener unreachable.",
    },
    ANSWER_LINES: {
      /** What the history in Details says while the issue's log is read, which Details opening
       *  asks for, and when it could not be, in the Activity tab's words; and what its Show more
       *  says while the next page of the log, which its press reads, is out, in the spec's words
       *  (`IssueHistory.tsx`). */
      loading_history: "Loading activity…",
      history_unreadable: "Could not load the activity.",
      loading_older: "Loading older",
      /** What the history in Details says, with Retry, when the runs of the issue's steps, which
       *  Details opening reads, could not be read (`history-tasks.tsx`'s `HistoryTasks`). */
      steps_unreadable: "Could not load the steps.",
      /** What the list of who worked the issue says while its read, which the reader opened, is
       *  out, and when it failed (`IssueCollaboratorList.tsx`): the Collaborators tab's words. */
      loading_collaborators: SHARED_ANSWER_LINES.loading_collaborators,
      collaborators_unreadable: SHARED_ANSWER_LINES.collaborators_unreadable,
      /** What Details' People section says when Dispatch refused the reader's Unsubscribe
       *  (`details-more.tsx`): today's issue header's words, with Retry beside them. */
      unsubscribe_failed: "Could not unsubscribe this agent.",
      /** What the facts of a question the reader is on say when the read of its edits and of who
       *  its answer reaches failed, with Retry beside it. That read is the question's own, which
       *  the facts send only while Details is open and only where the page holds no read of the
       *  issue's questions with their threads (`FocusedNodeFacts.tsx`). */
      ask_thread_unreadable: "Could not load this question's edits and who it reaches.",
    },
    CONTROL_LABELS: {
      /** The words of the list of who worked the issue, in Details' People section
       *  (`IssueCollaboratorList.tsx`): its three lists, of Legion's
       *  agents, of every other agent and of people, as the Collaborators tab drew them; how a
       *  person or an agent worked the issue, a reader's words for each of the server's `reasons`
       *  tokens, which that tab drew as they came; each Legion role's list, by the role's token; and
       *  what a Legion agent says of when it started and of the agent that replaced it. */
      collaborator_reasons: SHARED_CONTROL_LABELS.collaborator_reasons,
      collaborator_replaced_by: SHARED_CONTROL_LABELS.collaborator_replaced_by,
      collaborator_roles: SHARED_CONTROL_LABELS.collaborator_roles,
      collaborator_started: SHARED_CONTROL_LABELS.collaborator_started,
      collaborators_legion: SHARED_CONTROL_LABELS.collaborators_legion,
      collaborators_others: SHARED_CONTROL_LABELS.collaborators_others,
      collaborators_people: SHARED_CONTROL_LABELS.collaborators_people,
      /** The history's list as a reader hears it named, the Activity tab's name for the same list
       *  (`IssueHistory.tsx`); the line it draws where the reader's read mark stood as it first
       *  drew in this visit; and what one author's uploads within a minute say before the files
       *  they open (`history-entries.tsx`'s `Entry`). */
      history_list: "Issue activity",
      history_unread: "New since you last read",
      history_uploaded: "uploaded",
      /** What the history heads today's entries and yesterday's with (`history-model.ts`), the
       *  Activity tab's words: an older day is headed by its date,
       *  written out in the reader's locale (`dayLabel`). */
      history_today: "Today",
      history_yesterday: "Yesterday",
      /** What a line of the history calls a block it names by a UUID that no node of the issue
       *  carries now, in place of that id and the word before it (`history-model.ts`): an id is no
       *  name, so the line says what the block is rather than which one. */
      history_gone_block: "a block that is gone",
      /** What names a run's entry of the history, before its task and its step, "Run: Task
       *  default, Step 2" (`history-entries.tsx`'s `Entry`): the entry takes the focus Show more
       *  hands to it where it holds no control, and is heard by that name. */
      history_run: "Run",
      /** What a run of the issue's steps, an entry of the history (`history-entries.tsx`), calls
       *  its task, before the task's own name, and so does the heading of a task's group above
       *  the entries (`history-tasks.tsx`); the label of each field of a run, the Steps tab's
       *  columns, and of the step a failed or stopped run sent its task back to; and how a run
       *  ended, or that it runs, in the tab's words. */
      steps_task: "Task",
      step_fields: {
        agent: "Agent",
        attempt: "Attempt",
        ended: "Ended",
        model: "Model",
        result: "Result",
        returned_to: "Returned to",
        role: "Role",
        started: "Started",
        step: "Step",
        type: "Type",
      },
      step_results: {
        failed: "failed",
        passed: "passed",
        running: "running",
        stopped: "stopped",
      },
      /** Where a step the plan gives a task stands before any run of it, after the step's place
       *  and name in the list of the task's planned steps in its group above the history's entries
       *  (`history-tasks.tsx`'s `PlannedSteps`); a step a run has reached stands where that run
       *  does, in `step_results`' words. The Steps tab's words. */
      step_not_started: "not started",
      /** Draws the next entries of the history under the last one drawn, which reads the next
       *  page of the issue's log first where 20 or fewer entries read are left to draw and an
       *  older page is unread; and the word after the count of the entries read and not drawn
       *  that it says in brackets, "Show more (25 left)" (`IssueHistory.tsx`). Every other list
       *  of Details draws its next 20 entries by the same words, with the count of its entries
       *  not drawn (`details-list-pages.tsx`'s `useListPages`). */
      show_more: SHARED_CONTROL_LABELS.show_more,
      show_more_left: SHARED_CONTROL_LABELS.show_more_left,
      /** What the list of keys says of `t v` and `t o`, which open Details at the history and at
       *  the collaborators (`details-more.tsx`): each a whole phrase, so
       *  the list reads it as written. */
      open_history: "Open the issue's history in Details",
      open_collaborators: "Open the issue's collaborators in Details",
      /** What the facts of the row the reader is on call its kind, before the kind's own name,
       *  "Kind: Question" (`FocusedNodeFacts.tsx`). The issue's own facts name it by its kind
       *  before its title instead, "Issue: …". */
      node_kind: "Kind",
      /** What a question an agent session asked draws behind its asker's name, in the facts of
       *  the row the reader is on, once a press on that name opens them, as the ask card draws
       *  them (`FocusedNodeFacts.tsx`): the control that copies the session's ID, and the one
       *  that copies the title the session gave itself. The control that copies its tmux target
       *  draws the target itself. */
      session_id: "Session ID",
      session_title: "Session title",
      /** What the shell's indicator calls that Retry's write: the delivery sent to its agent again
       *  (`FocusedNodeFacts.tsx`). */
      retry_delivery: "Delivery to an agent again",
      /** What a handoff's opened fields call the fields every Legion handoff record carries: the
       *  four `legion handoff write` stamps, the commit a file-backed role's work was done against
       *  (`head`), and each entry of its `proof`, counted from 1 (`HistoryHandoff.tsx`). Any other
       *  field is called by the words its key spells. */
      handoff_fields: {
        completed: "Completed",
        head: "Commit",
        issue: "Issue",
        phase: "Phase",
        proof: "Proof",
        schemaVersion: "Format version",
      },
      /** Who a delivery of a mention or a message went to, where the delivery names no session: a
       *  role no session held, or no target at all. An address is no name, so the history's
       *  line and the focused row's delivery say what it is rather than where it was sent. */
      unnamed_recipient: "an agent",
      /** What the shell's indicator calls an Unsubscribe of Details' People section while its write
       *  is out, between the agent's name and the issue's key (`useIssueSubscribers.ts`): today's
       *  issue header's words. */
      unsubscribed_from: "unsubscribed from",
      /** What a handoff's line in the history draws between its writer and the session of the step
       *  it reports, where the record names one (`step_session`): the issue's Legion daemon writes
       *  a step's handoff as itself, for the session that held the step (`history-entries.tsx`). */
      handoff_for_step: "for",
    },
  },
  unasked: [],
  answers: [],
} as const satisfies PartWords;
