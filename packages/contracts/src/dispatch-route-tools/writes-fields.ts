import {
  ISSUE_LABEL_MAX,
  ISSUE_TITLE_MAX,
  MAX_ISSUE_ADVANCES,
  MAX_ISSUE_BLOCKERS,
  MAX_ISSUE_LABELS,
} from "../dispatch-api-constants";
import type { DispatchToolSpec } from "../dispatch-tools";
import { ISSUE_STATUSES } from "../dispatch-tools-constants";
import type { SchemaApi, SchemaNode } from "../tool-schema";

export const issueFieldWrites = ({
  ISSUE_REFERENCE,
  BOARD_NEIGHBOUR_REFUSAL,
  CHECK_WRITE_RULES,
  PLAN_TASK_WRITE_RULES,
  RELATED_CHECK_RESULT,
  SPEC_WRITING_POINTER,
  PRIORITY_SCHEDULING,
  BODY_BLOCK_RULE,
  ISSUE_UPDATE_RULE,
  componentsArgument,
  issueUpdateProblem,
}: {
  ISSUE_REFERENCE: string;
  BOARD_NEIGHBOUR_REFUSAL: string;
  CHECK_WRITE_RULES: string;
  PLAN_TASK_WRITE_RULES: string;
  RELATED_CHECK_RESULT: string;
  SPEC_WRITING_POINTER: string;
  PRIORITY_SCHEDULING: string;
  BODY_BLOCK_RULE: string;
  ISSUE_UPDATE_RULE: string;
  componentsArgument: <E extends SchemaNode<E>>(z: SchemaApi<E>) => E;
  issueUpdateProblem: (value: unknown) => string | undefined;
}) =>
  [
    {
      name: "dispatch_issue",
      order: 100,
      example: { project: "DSP", title: "Native workspace" },
      description:
        "Create a native Dispatch issue for newly tracked work. Search first with dispatch search; if potentially duplicate issues exist, this returns 409 POSSIBLE_DUPLICATE unless --force is set after reading them, or, when the refusal cannot be recorded, creates the issue and names the near copy to read in the result. " +
        "Where the spec is large, or changed in a way you cannot check alone, a fresh read-only reader can find its gaps and check its factual claims; a Legion architect uses the readers that its role text names. " +
        "A spec holding an ask block whose body breaks its content rule (one or more question paragraphs, then at most one bullet list of options, last) is refused with 400 INVALID_ASK_BLOCK. " +
        CHECK_WRITE_RULES +
        PLAN_TASK_WRITE_RULES +
        "Create a project only when a person asks for one; work that spans projects goes in the project that owns most of it. " +
        `${RELATED_CHECK_RESULT} With --force, the result also names each issue whose title you forced past. ` +
        `Do not use it when an existing issue already covers the work; read or update that issue instead. ${ISSUE_REFERENCE}`,
      arguments: (z) => ({
        project: z
          .string({ min: 1 })
          .describe(
            "Project key for the new issue. Every create needs one, also a create that names external."
          ),
        title: z
          .string({ max: ISSUE_TITLE_MAX })
          .describe(
            "Concise issue title, at most 1,000 characters. It describes the work or the problem. It names a person only when the work is about that person, never to say who asked for it."
          ),
        parent: z
          .string()
          .describe(
            "Optional parent issue, in any project. A new issue without its own priority takes the nearest priority above it. " +
              "A new issue with no priority under a P0 parent needs the p0 scope unless the parent's own architect qualifies " +
              "or the controller registered for the new issue's project uses its own broker credential. " +
              "The controller's credential must prove the registered session; a controller is bound for P0 only where its " +
              "project's daemon runs under dispatch_token_broker with controller_p0 on. The architect's credential must prove its " +
              "session when the parent's project requires proven sessions."
          )
          .optional(),
        blocked_by: z
          .array(z.string({ min: 1 }), { max: MAX_ISSUE_BLOCKERS })
          .describe(
            "The first list of issue keys a new issue waits on; a key of any project, so work tracked elsewhere can be named. Dispatch refuses a dependency cycle. After the issue exists, dispatch issue blocker add and dispatch issue blocker remove change only the named links."
          )
          .optional(),
        advances: z
          .array(z.string({ min: 1 }), { max: MAX_ISSUE_ADVANCES })
          .describe(
            "Ids of the deployment's priorities this issue advances, which dispatch priorities lists. A child inherits every priority the issues above it advance, so name here only what this issue adds."
          )
          .optional(),
        external: z
          .string()
          .describe(
            "Optional external issue reference, owner/repo#n: the GitHub issue to import into the project this call names. A reference already imported into that project answers its issue and creates nothing; one already imported into another project is refused with 400 EXTERNAL_PROJECT_MISMATCH."
          )
          .optional(),
        force: z
          .boolean()
          .describe(
            "Create even though POSSIBLE_DUPLICATE listed similar issues; pass it only after reading them."
          )
          .optional(),
        spec: z
          .string()
          .describe(`Optional initial primary-document markdown. ${SPEC_WRITING_POINTER}`)
          .optional(),
        labels: z
          .array(z.string({ min: 1, max: ISSUE_LABEL_MAX }), { max: MAX_ISSUE_LABELS })
          .describe(
            `Optional initial labels, at most ${MAX_ISSUE_LABELS} labels of up to ${ISSUE_LABEL_MAX} characters.`
          )
          .optional(),
        priority: z
          .number({ int: true, min: 0, max: 3 })
          .describe(
            "Optional coarse priority from 0 (P0, highest) to 3 (P3, lowest). " +
              PRIORITY_SCHEDULING +
              "To set 0, use a credential with the p0 scope " +
              "or the project's registered controller's own broker credential. A priority from 1 to 3 needs no scope. " +
              "A new issue without its own priority takes the nearest priority above it. A new issue with no priority " +
              "under a P0 parent needs the p0 scope unless the parent's own architect qualifies or the controller registered " +
              "for the new issue's project uses its own broker credential. The controller's credential must prove the " +
              "registered session; a controller is bound for P0 only where its project's daemon runs under dispatch_token_broker with controller_p0 on. " +
              "The architect's credential must prove its session when the parent's project requires proven sessions."
          )
          .optional(),
        assignee: z
          .string()
          .describe(
            "Email of the issue's assignee (someone who has signed in to Dispatch). This command defaults to your owner, the same-project parent's assignee, or the project's default. A question without an explicit recipient follows the issue's assignee, then the project's default. Set the assignee only when a person said who owns the issue."
          )
          .optional(),
        components: componentsArgument(z).optional(),
        repo: z
          .string()
          .describe(
            "The repository the issue targets, owner/name. When unset, the issue takes the nearest ancestor's in its own project, and an issue with none above it in its own project takes the project's default."
          )
          .optional(),
        due_date: z
          .string()
          .nullable()
          .optional()
          .describe(
            "The day the issue is due, YYYY-MM-DD, such as 2026-12-03, a day in the past included; null clears it, so the new issue has no due date, as when it is left out. Dispatch refuses any other form with 400 DUE_DATE_INPUT."
          ),
      }),
    },
    {
      name: "dispatch_issue_update",
      order: 200,
      example: {
        issue: "DSP-1",
        priority: 1,
        before: "DSP-2",
      },
      description:
        "Update an existing issue: move its lifecycle status, retitle it, add labels to it or " +
        "replace its labels, set " +
        "its priority, set or clear its assignee, link or remove a URL (the pull request that " +
        "delivers it, a run, a document), set its " +
        "route, set or clear its parent (--clear-parent clears it), replace the priorities it advances, attach it to " +
        "architecture components, set the repository it targets, set or clear its due date, or move " +
        "it in the one board order across every project. expected_sequence, the issue's last_seq as your own read of it " +
        "gave it, makes Dispatch refuse the write with 409 ISSUE_CHANGED when the issue has had an " +
        "event since that read. A sequence already stale when the call arrives changes nothing; with " +
        "include_children or unlink_children, the status change route checks it again at each " +
        "step, so another writer's event on the issue between steps stops the call at the next " +
        "step with 409 ISSUE_CHANGED, and the steps that committed before it stay, which the " +
        "refusal names. An ordinary close cannot use expected_sequence. A fold records its reason in the close and can use a sequence. " +
        "Change blocked-by links with dispatch issue blocker add and dispatch issue blocker remove. Status is one of " +
        `${ISSUE_STATUSES.join(", ")}; outside Legion, move it yourself as the work advances; inside ` +
        "Legion the daemon moves it. labels_add adds labels and keeps every label the issue holds; " +
        "labels replaces the whole set, so a label it does not name is removed, and the two never " +
        "go together. A non-empty external_links is " +
        "merged into the issue's existing links by URL, so linking the pull request you just opened " +
        "keeps every earlier link; an empty external_links removes every link instead. " +
        "remove_external_link removes one linked URL, matched exactly, and keeps every other link, " +
        "its kind and its order; removing the last link leaves none. The write is fenced on " +
        "expected_sequence, or on the last_seq of the command's own read of the issue when the " +
        "call gives none, so a concurrent change is refused with 409 ISSUE_CHANGED. A URL the " +
        "issue does not link, or a read with no valid last_seq, is refused before any write. " +
        "remove_external_link never goes with external_links, reason or status done. On the going " +
        "catalogue it is CLI-only: the catalogue refuses it with 400 GOING_INPUT, naming dispatch " +
        "issue-update --remove-external-link. " +
        "components replaces the issue's own attachment. Closing an issue " +
        "(status done) requires reason, the note that says why: it is posted on the issue as a " +
        "message, then the issue closes, so the close carries its note; closing an issue that is " +
        "already closed is refused (ISSUE_CLOSED) before anything is posted. Reason goes only " +
        "with status done. Closing an issue withdraws every open ask " +
        "it holds (resolution kind withdrawn, naming the closer), and reopening it brings exactly " +
        "those asks back. " +
        "A close of an issue with a merged pull request is refused with " +
        "409 ISSUE_CHECKS_NOT_PASSING while any check of its Verification document, including after_merge checks, " +
        "does not pass at the head where dispatch results --issue <KEY> compares it. If every check that does not pass " +
        "could not be read (read_failed), Dispatch returns 503 ISSUE_CHECKS_UNREADABLE and asks the caller to retry. " +
        "Both refusals leave the issue open, name the first ten checks that do not pass and the number of any more, " +
        "and give the command that shows them all. Close the issue once every check passes, or remove checks that no " +
        "longer apply from its Verification document. An issue with no merged pull request or no Verification document " +
        "closes as before. A status change's dry run answers the same check refusal. A real status change checks all " +
        "issues it would close before changing any status. Document versions settled before a recheck are saved even " +
        "if the recheck refuses. Retry 503 ISSUE_CHECKS_CHANGED if the stored inputs keep changing. " +
        "409 ISSUE_CLOSE_BASIS_CHANGED means the close also changes the pull requests that decide its checks; " +
        "save the links, repository, or parent first, then retry. " +
        "Dispatch puts the statuses in three groups: not started (triage, icebox, backlog), in work " +
        "(todo, in_progress, testing, needs_review, retro) and done. A closed issue has no open " +
        "issue below it. Where Dispatch keeps this rule for a project, it refuses with 409 " +
        "PARENT_STATUS_CONFLICT a close of an issue of that project while any issue below it is " +
        "open, and a create or a move of an open issue to a place below a closed issue of that " +
        "project; the refusal names each issue that holds the rule. A status change that reopens " +
        "an issue moves each closed issue above it in such a project to in_progress in the same " +
        "write. In a listed Legion tree, a child that has not started or been paused can be moved to todo " +
        "by its managing architect on a proven session. Other agent status changes on those children and " +
        "agent reopens of closed children are refused with STATUS_WRITE_NOT_PERMITTED. Only a person or " +
        "the project's controller removes the legion label (LEGION_LABEL_NOT_PERMITTED). " +
        "Where the project's proven sessions are on, an agent other than the project's controller cannot " +
        "move work in a Legion tree to triage, icebox, backlog or done, or change its parent (a clear, each " +
        "open child unlink_children would take off, or any move): Dispatch refuses the write with " +
        "STATUS_WRITE_NOT_PERMITTED, and a " +
        "person or the controller can make it. The managing architect has two exceptions: in a project the " +
        "parent-status rule does not list, it can move its child in todo or in flight to backlog; and it can " +
        "move work under another issue of its own tree. " +
        "include_children and unlink_children tell Dispatch what to do with the open issues under " +
        "the issue. Each goes with status alone, with reason when the status is done, and with " +
        "expected_sequence when it is not, and include_children does not go with unlink_children. " +
        "With status done, include_children closes the open issues under the issue together with it " +
        "if the caller may close each of them. " +
        "A closed issue still takes messages and comments, though not asks or artifacts; of this " +
        "tool's fields it takes only a board move " +
        "(before, after), components, " +
        "a reopening status (any status but done), and an external_links write that adds no new " +
        "link (so a link can move to the issue that replaced it); everything else, priority " +
        "included, waits for the reopen. " +
        "priority is yours to set and a human overrides it. assignee is the issue's owner. " +
        "An ask without an explicit recipient waits on the assignee, or on the project's default " +
        "while the issue is unassigned. Passing null clears the issue's assignee; it does not " +
        "change asks with an explicit recipient. " +
        "Set the assignee when a person said who owns the work, as you " +
        "file the issue or hand it over. before and after move the issue in " +
        "the one board order across every project: before puts it above that issue, after below, and both together " +
        "land it between them, each an issue of any project you may see. The board order is one agent's to keep; in a Legion " +
        "deployment that is the controller. Never reassign an issue a person holds to get a " +
        "faster answer: who holds it is their call. At least one " +
        `field besides issue is required. ${ISSUE_REFERENCE}`,
      arguments: (z) => ({
        issue: z.string().describe(ISSUE_REFERENCE),
        status: z.enum(ISSUE_STATUSES).describe("New lifecycle status.").optional(),
        reason: z
          .string()
          .describe(
            `Required with status done, and only with it: why the issue is closing. A fold records the reason on the close event. An ordinary close posts it as a message first. ${BODY_BLOCK_RULE}`
          )
          .optional(),
        folded_into: z
          .string()
          .describe(
            "The issue that carries the work of a cancelled child. With status done and reason, its current parent's proven architect records the fold without passing the child's checks."
          )
          .optional(),
        include_children: z
          .boolean()
          .describe(
            "With status, also write that status on each open issue under this issue, at any depth, whose status is in another group: with status done, it closes them together with this issue. Not with unlink_children."
          )
          .optional(),
        unlink_children: z
          .boolean()
          .describe(
            "With status, also remove each open child from this issue, so that it has no parent. Each child keeps its status, and a done child stays."
          )
          .optional(),
        title: z
          .string({ min: 1, max: ISSUE_TITLE_MAX })
          .describe(
            "Replacement title, at most 1,000 characters. It describes the work or the problem. It names a person only when the work is about that person, never to say who asked for it."
          )
          .optional(),
        labels: z
          .array(z.string({ min: 1, max: ISSUE_LABEL_MAX }), { max: MAX_ISSUE_LABELS })
          .describe(
            `Replacement label set, at most ${MAX_ISSUE_LABELS} labels of up to ${ISSUE_LABEL_MAX} characters; replaces every existing label, so a label it does not name is removed. To add labels and keep the others, use labels_add. Not with labels_add.`
          )
          .optional(),
        labels_add: z
          .array(z.string({ min: 1, max: ISSUE_LABEL_MAX }), { max: MAX_ISSUE_LABELS })
          .describe(
            `Labels to add, at most ${MAX_ISSUE_LABELS} of up to ${ISSUE_LABEL_MAX} characters: each is added to the labels the issue holds when the write lands, and every label it holds stays; the issue holds at most ${MAX_ISSUE_LABELS} in all. Not with labels.`
          )
          .optional(),
        priority: z
          .number({ int: true, min: 0, max: 3 })
          .nullable()
          .optional()
          .describe(
            "Coarse priority from 0 (P0, highest) to 3 (P3, lowest), or null to clear it. " +
              PRIORITY_SCHEDULING +
              "A write that changes the issue's " +
              "own priority to 0 needs the p0 scope or the project's registered controller's own broker credential. " +
              "A clear of the issue's own priority needs the p0 scope when the issue goes from non-P0 to inherited P0, unless " +
              "its project's registered controller uses its own broker credential. The controller's credential must prove " +
              "the registered session; a controller is bound for P0 only where its project's daemon runs under " +
              "dispatch_token_broker with controller_p0 on. A clear of an own 0 needs neither."
          ),
        assignee: z
          .string()
          .nullable()
          .optional()
          .describe(
            "Email of the issue's assignee (someone who has signed in to Dispatch); null unassigns the issue. Asks without an explicit recipient then wait on the project's default. Set it only when a person said who owns the issue."
          ),
        external_links: z
          .array(z.string({ min: 1 }))
          .describe(
            "URLs to link; a non-empty list merges into the issue's existing external links by URL, an empty list removes every link instead."
          )
          .optional(),
        remove_external_link: z
          .string({ min: 1 })
          .describe(
            "One URL the issue links, matched exactly, to remove; every other link keeps its kind and its order. The write is fenced on expected_sequence, or on the last_seq of the command's own read of the issue. A URL the issue does not link is refused before any write. Not with external_links, reason or status done. CLI-only on the going catalogue, which refuses it with 400 GOING_INPUT."
          )
          .optional(),
        route: z
          .string()
          .describe("Route the issue to role:<name> or session:<id>; an empty string clears it.")
          .optional(),
        parent: z
          .string()
          .nullable()
          .optional()
          .describe(
            "Parent issue key, in any project. Null clears the parent. A parent in another project passes on no repository, " +
              "components or legion label. An issue with no priority of its own takes the nearest priority above it in any project. " +
              "A move under a parent that changes the issue from non-P0 to inherited P0 needs the p0 scope unless the registered " +
              "controller of the moved issue's project uses its own broker credential. The controller's credential must prove " +
              "the registered session; a controller is bound for P0 only where its project's daemon runs under " +
              "dispatch_token_broker with controller_p0 on. A move that leaves priorities unchanged or sets no parent needs neither."
          ),
        advances: z
          .array(z.string({ min: 1 }), { max: MAX_ISSUE_ADVANCES })
          .describe(
            "Replacement list of priority ids this issue advances, which dispatch priorities lists; [] clears the issue's own, leaving every priority it inherits from the issues above it. Without advances_revision, Dispatch takes a list that adds or removes one priority, and refuses a list that changes two or more with 409 ADVANCES_REVISION, which names the issue's revision."
          )
          .optional(),
        advances_revision: z
          .number()
          .describe(
            "The issue's advances revision, which the Advances line of dispatch read --issue <KEY> prints and a 409 ADVANCES_REVISION names. To change two or more priorities, read the issue, then send this revision with the whole list you mean. Alone it changes nothing."
          )
          .optional(),
        expected_sequence: z
          .number({ int: true, min: 1 })
          .describe(
            "The issue's last event sequence (last_seq) as your own read of the issue gave it; dispatch api --path /api/v1/issues/<KEY> answers it. Dispatch makes the write only when the issue has had no event since that read, and otherwise refuses it with 409 ISSUE_CHANGED: read the issue again and decide again. A sequence that is stale when the call arrives changes nothing. With include_children or unlink_children, the status change route checks the sequence again at each step, so another writer's event on the issue between steps stops the call at the next step with 409 ISSUE_CHANGED; the steps that committed before it stay, and the refusal names them. It goes with every field of the update, and with include_children and unlink_children. It does not go with reason or status done: a close posts its reason as a message before the close is sent, and that message moves the sequence. Alone it changes nothing."
          )
          .optional(),
        components: componentsArgument(z).optional(),
        repo: z
          .string()
          .describe(
            "The repository the issue targets, owner/name. An empty string clears it, so the issue takes the nearest ancestor's in its own project, or the project's default, again."
          )
          .optional(),
        due_date: z
          .string()
          .nullable()
          .optional()
          .describe(
            "The day the issue is due, YYYY-MM-DD, such as 2026-12-03, a day in the past included; null clears it. Dispatch refuses any other form with 400 DUE_DATE_INPUT."
          ),
        before: z
          .string()
          .describe(
            `Move the issue directly above this issue in the one board order across every project: a key of an issue of any project you may see. With after, the issue lands between the two; alone, directly above it. Each project's board shows its own issues in that order. ${BOARD_NEIGHBOUR_REFUSAL}`
          )
          .optional(),
        after: z
          .string()
          .describe(
            `Move the issue directly below this issue in the one board order across every project: a key of an issue of any project you may see. With before, the issue lands between the two; alone, directly below it. Each project's board shows its own issues in that order. ${BOARD_NEIGHBOUR_REFUSAL}`
          )
          .optional(),
      }),
      validation: {
        check: (value) => issueUpdateProblem(value) === undefined,
        message: ISSUE_UPDATE_RULE,
        refusal: (value) => issueUpdateProblem(value) ?? ISSUE_UPDATE_RULE,
      },
      strict: true,
    },
    {
      name: "dispatch_issue_blocker_add",
      order: 300,
      example: { issue: "DSP-1", blocked_by: ["DSP-2"] },
      description:
        "Add the named blocked-by links to an issue; it changes only those links, and every other " +
        "link of the issue stays. Dispatch applies the change inside its own write, so a writer " +
        "changing the issue's links at the same time loses nothing. A key the issue is already " +
        "blocked by changes nothing. It prints the issue's whole list after the write, the keys it " +
        "added, and each named key the issue was already blocked by. 400 BLOCKED_BY_INPUT: a named " +
        "key is the issue itself, names no issue or one the credential cannot see, or the write " +
        `would leave more than ${MAX_ISSUE_BLOCKERS} links. 409 DEPENDENCY_CYCLE: a named key ` +
        "would make the issue wait on itself. 409 ISSUE_CLOSED: the issue is closed; reopen it " +
        "first. A refusal changes no link. On a Dispatch server older than this command it exits 1 " +
        "and changes nothing. To move a wait to another issue, add the new link first, then remove " +
        `the old one with dispatch issue blocker remove. ${ISSUE_REFERENCE}`,
      arguments: (z) => ({
        issue: z.string().describe(ISSUE_REFERENCE),
        blocked_by: z
          .array(z.string({ min: 1 }), { min: 1, max: MAX_ISSUE_BLOCKERS })
          .describe(
            `Issue keys whose blocked-by links to add, from 1 to ${MAX_ISSUE_BLOCKERS}; a key already linked changes nothing.`
          ),
      }),
      strict: true,
    },
    {
      name: "dispatch_issue_blocker_remove",
      order: 400,
      example: { issue: "DSP-1", blocked_by: ["DSP-2"] },
      description:
        "Remove the named blocked-by links from an issue; it changes only those links, and every " +
        "other link of the issue stays. Dispatch applies the change inside its own write, so a " +
        "writer changing the issue's links at the same time loses nothing. A key the issue is not " +
        "blocked by changes nothing, and Dispatch checks no removed key. It prints the issue's whole " +
        "list after the write, the keys it removed, and each named key the issue was not blocked " +
        "by. 409 ISSUE_CLOSED: the issue is closed; reopen it first. A refusal changes no link. On " +
        "a Dispatch server older than this command it exits 1 and changes nothing. To move a wait " +
        "to another issue, add the new link with dispatch issue blocker add first, then remove the " +
        `old one. ${ISSUE_REFERENCE}`,
      arguments: (z) => ({
        issue: z.string().describe(ISSUE_REFERENCE),
        blocked_by: z
          .array(z.string({ min: 1 }), { min: 1, max: MAX_ISSUE_BLOCKERS })
          .describe(
            `Issue keys whose blocked-by links to remove, from 1 to ${MAX_ISSUE_BLOCKERS}; a key not linked changes nothing.`
          ),
      }),
      strict: true,
    },
    {
      name: "dispatch_claim",
      order: 500,
      example: { issue: "DSP-1" },
      description:
        "Claim a Dispatch issue before you start implementing it, so no other session takes the same work, " +
        "and release it when you stop. Pass the issue alone to claim it, or --release to give it up. " +
        "Your claim records your own session and shows on every read of the issue: the dashboard header, the " +
        "issue list and board, dispatch read, and dispatch issues. While you hold it, a person's answers, " +
        "comments and messages on the issue reach your session directly (a new comment that mentions you " +
        "arrives once, as the mention, when the mention reached you; when the mention's send fails, the " +
        "comment still reaches you directly; a mention whose receipt timed out can arrive twice, and the " +
        "second copy is the same comment); an agent's events and every other change on the issue still " +
        "need a subscription to it, except in an ask you follow: anyone else's answer, hand-back, " +
        "resolution or edit of it (other than a quiet one), and every reply there (new, edited, resolved " +
        "or reopened), reach you " +
        "as its follower. Claiming is refused with 409 ISSUE_CLAIMED " +
        "when another session holds the issue and is still running; the refusal names that session, so talk to " +
        "it instead of working the same issue in parallel. When a human holds the claim the refusal names the " +
        "person, not a session: there is nothing running to message, so ask them on the issue rather than " +
        "taking it. 409 CLAIM_CONTENDED means the issue changed " +
        "hands twice while your call ran, so nothing was applied and nobody's liveness was checked: read " +
        "the issue and decide again. A claim whose session is no longer running may be " +
        "taken: the takeover is recorded on the issue and the session that lost it is told. A claim is not the " +
        "issue's status — claiming moves nothing, and the result names who moves the status: you, with " +
        "dispatch issue-update, or Legion's daemon on an issue it runs, which undoes a status that " +
        "anyone else writes there. A claim is released by its holder or any human, and by " +
        "any agent once the holder's session is no longer running. " +
        ISSUE_REFERENCE,
      arguments: (z) => ({
        issue: z.string().describe(ISSUE_REFERENCE),
        release: z
          .boolean()
          .describe("Give up your claim instead of taking it; the issue's status does not change.")
          .optional(),
      }),
      strict: true,
    },
  ] as const satisfies readonly DispatchToolSpec[];

export const askFollowerWrites = ({
  FOLLOW_TARGET_RULE,
  followTargetArguments,
  followTargetValidation,
}: {
  FOLLOW_TARGET_RULE: string;
  followTargetArguments: DispatchToolSpec["arguments"];
  followTargetValidation: NonNullable<DispatchToolSpec["validation"]>;
}) =>
  [
    {
      name: "dispatch_follow",
      order: 1200,
      example: { ask: "01234567-0000-4000-8000-000000000001" },
      description:
        "Follow an ask or a comment thread, so what is written in it reaches this session directly. " +
        "Every session that opens or replies to an ask follows it: its answer, edits, resolution and replies reach that session. " +
        "Every session that writes a comment in a thread follows that thread: its later replies, and their edits and deletes, " +
        "reach that session; the thread's resolution and reopening reach the author of its first comment, and a person's also reach " +
        "the issue's claim holder and the session the issue is routed to, as every comment event a person writes does. " +
        "Follow to rejoin an ask or a thread this session left with dispatch unfollow, or to hear one it never wrote in. " +
        "A comment in an ask's thread is refused with 409 ASK_THREAD: follow that ask instead, naming it with ask. " +
        `${FOLLOW_TARGET_RULE} Whole-issue subscription is separate: envoy_subscribe notifications.dispatch.issue.<KEY>.>`,
      arguments: followTargetArguments,
      validation: followTargetValidation,
      strict: true,
    },
    {
      name: "dispatch_unfollow",
      order: 1300,
      example: { comment: "01234567-0000-4000-8000-000000000001" },
      description:
        "Unfollow an ask, or leave a comment thread. " +
        "Leaving a comment thread stops its later replies, their edits and deletes, and its resolution and reopening from reaching this session, " +
        "including what reached it as a writer of the thread's document or of the issue's spec. " +
        "A reply that mentions this session still reaches it, and this session's next comment in the thread rejoins it. " +
        "The session that holds the issue's claim keeps getting every reply, and the thread's resolution and reopening, " +
        "until it releases the claim (dispatch claim --release), and a session the issue is routed to keeps getting them while the route names it. " +
        "Unfollowing an ask stops what reached this session as the ask's follower; the issue's claim holder and the session the issue is routed to " +
        "still get a person's answer and replies on it, and so does a writer of the issue's spec on an issue nobody routes or claims. " +
        "A comment in an ask's thread is refused with 409 ASK_THREAD: unfollow that ask instead, naming it with ask. " +
        `${FOLLOW_TARGET_RULE} dispatch follow rejoins either.`,
      arguments: followTargetArguments,
      validation: followTargetValidation,
      strict: true,
    },
  ] as const satisfies readonly DispatchToolSpec[];
