import {
  ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS,
  ISSUE_LABEL_MAX,
  ISSUE_TITLE_MAX,
  MAX_ISSUE_ADVANCES,
  MAX_ISSUE_BLOCKERS,
  MAX_ISSUE_LABELS,
} from "../dispatch-api-constants";
import type { DispatchToolSpec } from "../dispatch-tools";
import { ISSUE_STATUSES } from "../dispatch-tools-constants";
import type { SchemaApi, SchemaNode } from "../tool-schema";

const CREATE_INHERITED_P0_RULE =
  "Without its own priority, the new issue inherits from the nearest ancestor with a priority. " +
  "Inheriting P0 from a parent requires the p0 scope unless the controller of the new issue's project or the parent's managing architect files it. " +
  "The controller must use a broker credential that proves its registered session. " +
  "The new issue's project daemon must use dispatch_token_broker with controller_p0 on. " +
  "The architect must prove its session if the parent's project requires proven sessions.";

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
        "Create an issue for work not yet tracked. Search with dispatch search first. Read or update an existing issue that covers the work. " +
        "If Dispatch refuses a near-duplicate, read each match. Use --force only if none covers the work. " +
        "If Dispatch cannot record a duplicate refusal, it creates the issue and names a near copy to read. " +
        "Importing with --external skips the duplicate check. " +
        `${RELATED_CHECK_RESULT} If --force bypassed a refusal, the result lists those matches.`,
      arguments: (z) => ({
        project: z
          .string({ min: 1 })
          .describe(
            "Project key, also required when importing with external. For work spanning projects, use the project that owns most of it."
          ),
        title: z
          .string({ max: ISSUE_TITLE_MAX })
          .describe(
            `Describe the work or problem in at most ${ISSUE_TITLE_MAX} UTF-16 units. Name a person only if the work concerns them.`
          ),
        parent: z
          .string()
          .describe(`Parent issue key, in any project. ${CREATE_INHERITED_P0_RULE}`)
          .optional(),
        blocked_by: z
          .array(z.string({ min: 1 }), { max: MAX_ISSUE_BLOCKERS })
          .describe(
            "Issue keys this issue must wait for, from any project. Dispatch refuses cycles. After creation, use dispatch issue blocker add or dispatch issue blocker remove."
          )
          .optional(),
        advances: z
          .array(z.string({ min: 1 }), { max: MAX_ISSUE_ADVANCES })
          .describe(
            "List priority IDs from dispatch priorities. Name only priorities this issue adds to those it inherits from its ancestors."
          )
          .optional(),
        external: z
          .string()
          .describe(
            "Import a GitHub issue as owner/repo#n. A prior import into this project returns the existing issue. " +
              "If another project imported it, Dispatch refuses with EXTERNAL_PROJECT_MISMATCH."
          )
          .optional(),
        force: z
          .boolean()
          .describe(
            "Create after a near-duplicate refusal. Read all listed issues first and use this flag only for distinct work."
          )
          .optional(),
        spec: z
          .string()
          .describe(
            `Initial spec in Markdown. ${SPEC_WRITING_POINTER} ` +
              "Use a fresh read-only reader when the spec is large or you cannot check a change alone. Legion architects use the readers their role names. " +
              "On INVALID_ASK_BLOCK, follow the message: an ask block holds one or more question paragraphs, then at most one bulleted list of options. " +
              CHECK_WRITE_RULES +
              PLAN_TASK_WRITE_RULES
          )
          .optional(),
        labels: z
          .array(z.string({ min: 1, max: ISSUE_LABEL_MAX }), { max: MAX_ISSUE_LABELS })
          .describe(
            `Supply at most ${MAX_ISSUE_LABELS} initial labels, each up to ${ISSUE_LABEL_MAX} UTF-16 units.`
          )
          .optional(),
        priority: z
          .number({ int: true, min: 0, max: 3 })
          .describe(
            "Set priority from 0 (P0, highest) to 3 (P3, lowest). " +
              PRIORITY_SCHEDULING +
              "Setting P0 requires the p0 scope or the new issue's registered project controller. " +
              "P1 through P3 need no p0 scope. " +
              CREATE_INHERITED_P0_RULE
          )
          .optional(),
        assignee: z
          .string()
          .describe(
            "Set the assignee only when a person names the work's owner. Use the email of someone who has signed in to Dispatch. " +
              "If omitted, Dispatch uses your credential's owner, the same-project parent's assignee, or the project's default, in that order."
          )
          .optional(),
        components: componentsArgument(z).optional(),
        repo: z
          .string()
          .describe(
            "Target repository as owner/name. If omitted, use the nearest same-project ancestor's repository or the project's default."
          )
          .optional(),
        due_date: z
          .string()
          .nullable()
          .optional()
          .describe("Due date as YYYY-MM-DD. Past dates are accepted. Omit it for no due date."),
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
      dryRunHelp:
        "Validate the arguments and print them as JSON without updating the issue. " +
        "If --label breaks a label limit, the dry run reads the issue, since the issue's own imported repository label is exempt. " +
        "If it cannot read the issue, it refuses any other label over a limit, and passes with a warning if that exemption could cover the rest.",
      description:
        "Update at least one field on an issue. Change blockers with dispatch issue blocker add or dispatch issue blocker remove. " +
        "Legion's daemon records ordinary progress. To stop a local team and keep its plan tasks, a person or the proven project controller can move its issue to backlog. " +
        "A proven managing architect can move an active child in its tree to backlog. The controller orders the board. " +
        "Closing withdraws open asks. Reopening restores eligible withdrawn asks. Check the open asks after reopening. " +
        "If a document is deleted, its ask blocks and requests to approve it stay resolved. An ordinary ask that quotes the deleted document can still reopen. " +
        "If an approval request fails the spec check, its resolution records the findings. The issue still reopens. " +
        "Catalogue calls do not post a close-reason comment. Use the CLI to close with a reason, move by before or after, or merge or remove external links. " +
        "A fold records the reason on the cancelled child's close event. Use folded_into to name the carrier and expected_sequence to bind the original child revision. " +
        "An ended close (ended true, with status done, reason and expected_sequence) sends one reasoned close request to POST /api/v2/issues/{key}/close. " +
        "Use it only for work that was abandoned or superseded, and say so in the reason; delivered work whose checks fail or have not run needs a fix, not an ended close. " +
        "An ordinary close of an issue with a merged pull request is refused with " +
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
        "The example is for the CLI. The version 1 catalogue forwards arguments as supplied. Its PATCH takes a nested rank object and structured external_links. " +
        "To change children, use --include-children or --unlink-children, not both. " +
        "Both flags skip children outside your credential's scope or hidden from you. They skip descendants reached through those children. " +
        "The parent-status rule can still refuse a close because of a skipped open descendant. Each planned change needs permission. " +
        "On a closed issue, change board rank or components, reopen it, or change external links without adding any URLs. " +
        "On a Done issue, you can remove labels in a separate update. Send only the labels you want to keep, using their existing spelling. " +
        "Reopen it before making other changes. It still accepts comments and messages, but not asks or artifacts. " +
        "Where the parent-status rule applies, a closed issue cannot have open descendants. " +
        "On PARENT_STATUS_CONFLICT, read the issues listed in the refusal before changing status or parent. " +
        "Reopening an issue also moves its closed ancestors in projects with that rule to in_progress. " +
        "In a protected Legion tree, a proven managing architect may move an unstarted, unpaused child to todo. " +
        "In listed projects and projects with proven sessions enabled, that architect may park an active child in backlog, but not one waiting in todo. " +
        "The same architect session may resume its own park if the child is still under that parent and can run. " +
        "Where proven sessions are enabled, an agent other than the project's controller cannot otherwise move Legion work to triage, icebox, backlog or done, " +
        "or change its parent (clear it, set it, or take off an open child with unlink_children). " +
        "A person or the controller can make these writes. " +
        "The managing architect can still fold a cancelled child with folded_into, and move work under another issue of its own tree. " +
        "A person or the child's proven project controller can reopen a closed child. " +
        "If Dispatch refuses a status change with STATUS_WRITE_NOT_PERMITTED, use the authorized person, controller, or daemon. " +
        "On LEGION_LABEL_NOT_PERMITTED, ask a person or the project's proven controller to remove the legion label.",
      arguments: (z) => ({
        issue: z.string().describe(ISSUE_REFERENCE),
        status: z.enum(ISSUE_STATUSES).describe("New lifecycle status.").optional(),
        reason: z
          .string()
          .describe(
            "With status done, give a nonblank reason. Omit reason with other statuses. A fold records its reason on the close event; an ended close sends it as the reason of its close request. " +
              "For an ordinary close, the CLI first sends the close as a dry run, with any link, repository or parent change of the call, then writes the call's other fields, then closes the issue and stores the reason in one write. " +
              "Dispatch keeps the reason as a comment on the issue, which the issue's Threads show under All. A link to an agent in it does not wake that agent. " +
              "The CLI writes nothing if the issue is already closed on the first read or the dry run refuses the close. " +
              "If the dry run returns PARENT_STATUS_CONFLICT and the call changes no other field, the CLI still attempts the close. " +
              "A refused close stores no reason, and the refusal names the other changes that are already written. " +
              "If the answer of the close is lost, read the issue. If it is not done, that close stored no reason: send it again. If it is done, its comments hold the reason: do not post it once more. " +
              BODY_BLOCK_RULE
          )
          .optional(),
        folded_into: z
          .string()
          .describe(
            "The issue that carries the work of a cancelled child. From its current parent's proven session, run " +
              "dispatch issue-update --issue <child> --status done --folded-into <carrier> --reason '<why>' --expected-sequence <last_seq>."
          )
          .optional(),
        ended: z
          .boolean()
          .describe(
            "Close a child whose work was abandoned or superseded, and say so in the reason. Do not end delivered work whose checks fail or have not run: fix it. " +
              "From the proven session of the architect of the child's current parent, or of the nearest issue above it in its Legion tree that has a proven architect " +
              "when the child has no other proven architect, run dispatch issue-update --issue <child> --status done --ended --reason '<why>' --expected-sequence <last_seq>. " +
              "The tree of the child, and of each ancestor, is the one the Legion daemon reports for it or, where it reports none, for its nearest ancestor that reports one. " +
              "The walk stops at the Legion-labelled root, at an issue that reports itself as its tree's root, at an ancestor whose key is the child's tree, " +
              "and before an ancestor whose tree differs from the child's. " +
              "An ancestor whose key is the child's tree counts as reporting that tree. While the child's tree is known, an ancestor whose tree is unknown, " +
              "as neither it nor any issue above it reports one, counts as another tree: it stops the walk, and as the parent it bars the parent's architect. " +
              "While the child's own tree is unknown, no tree stops the walk. " +
              "The parent's architect may not cancel a child that reports itself as a tree root, a child whose key is its own tree, " +
              "or one whose tree differs from the parent's. The reason needs a visible character: a letter, digit, punctuation mark or symbol. " +
              "The CLI sends one request to POST /api/v2/issues/{key}/close with a new request_id, expected_revision and the reason, posts no separate message, " +
              "and prints Dispatch's answer: closed as cancelled, closed as verified, or the refusal with its code. " +
              "Dispatch refuses it with 409 CLOSE_CHILD_OPEN while a direct child of the issue is not done. When nothing blocks a verified close, Dispatch closes the issue as verified. " +
              "Otherwise it records a cancelled close with the request_id and the reason, never a pass, and keeps the check results. " +
              "Dispatch counts a cancelled blocker as met, so work that waits on the child can start after the close: before the close, move or remove the link of each issue that waits on the child. " +
              "Give ended with status done, a reason and expected_sequence alone, and without folded_into."
          )
          .optional(),
        include_children: z
          .boolean()
          .describe(
            "Update open descendants at any depth whose status is in a different group from the requested status. The groups are triage/icebox/backlog, todo/in_progress/testing/needs_review/retro, and done. " +
              "In the CLI, give --status with this flag. Add --reason for done, or optionally --expected-sequence for another status. Omit other update fields. " +
              "For done, the command closes the descendants and the issue in one write. For another status, it moves descendants deepest first, then the issue, in separate writes: check the refusal for committed steps before retrying."
          )
          .optional(),
        unlink_children: z
          .boolean()
          .describe(
            "Detach open direct children in scope and in view without changing their status. Closed children stay. " +
              "In the CLI, give --status with this flag. Add --reason for done, or optionally --expected-sequence for another status. Omit other update fields. " +
              "For done, the command makes all changes in one write. For another status, a refusal can leave earlier steps committed: check the refusal for those steps before retrying."
          )
          .optional(),
        title: z
          .string({ min: 1, max: ISSUE_TITLE_MAX })
          .describe(
            `Describe the work or problem in at most ${ISSUE_TITLE_MAX} UTF-16 units. Name a person only if the work concerns them.`
          )
          .optional(),
        labels: z
          .array(z.string({ min: 1 }))
          .describe(
            `Replace the label set. Supply at most ${MAX_ISSUE_LABELS} labels, each up to ${ISSUE_LABEL_MAX} UTF-16 units. ` +
              "The issue's own imported repository label is exempt from both limits when you send it back, but not in a row of a Going plan. " +
              "Use labels or labels_add, not both."
          )
          .optional(),
        labels_add: z
          .array(z.string({ min: 1, max: ISSUE_LABEL_MAX }), { max: MAX_ISSUE_LABELS })
          .describe(
            `Keep existing labels and add more. Each new label covers at most ${ISSUE_LABEL_MAX} UTF-16 units. ` +
              `Dispatch refuses more than ${MAX_ISSUE_LABELS} supplied entries before deduplication. ` +
              `It then adds distinct additions to the held count, even if they match held labels. It refuses totals above ${MAX_ISSUE_LABELS}. ` +
              "The issue's own imported repository label is exempt from the held count."
          )
          .optional(),
        priority: z
          .number({ int: true, min: 0, max: 3 })
          .nullable()
          .optional()
          .describe(
            "Set priority from 0 (P0) to 3 (P3). Clear with --clear-priority in the CLI or JSON null in a tool call. " +
              PRIORITY_SCHEDULING +
              "Changing the issue's priority to P0 or clearing a non-P0 priority to inherit P0 needs the p0 scope or a broker credential. " +
              "The broker credential must prove the project's registered controller session. The daemon must use dispatch_token_broker with controller_p0 on. " +
              "Clearing the issue's own P0 needs neither."
          ),
        assignee: z
          .string()
          .nullable()
          .optional()
          .describe(
            "Use the email of a person who has signed in to Dispatch. Change the assignee only when a person names the new owner. " +
              "Unassign with --clear-assignee in the CLI or JSON null in a tool call. For asks with no explicit recipient, the project's default becomes the fallback person."
          ),
        external_links: z
          .array(z.string({ min: 1 }))
          .describe(
            "In the CLI, --external-link merges URLs by exact match. Use --clear-external-links to remove every link. The CLI sends an empty list for that flag."
          )
          .optional(),
        remove_external_link: z
          .string({ min: 1 })
          .describe(
            "Remove one exact URL and keep all other links, including their kind and order. " +
              "The URL must already be linked. This uses expected_sequence or the sequence from the command's own read. " +
              "Without a valid sequence, nothing is written. On ISSUE_CHANGED, read the issue again before retrying. " +
              "Remove a URL separately from external_links or a close. Use dispatch issue-update --remove-external-link; no route of the catalogue takes this field."
          )
          .optional(),
        route: z
          .string()
          .describe(
            "Route to role:<name> or session:<id>. Pass an empty string to clear the route."
          )
          .optional(),
        parent: z
          .string()
          .nullable()
          .optional()
          .describe(
            "Parent issue key, in any project. Remove it with --clear-parent in the CLI or JSON null in a tool call. " +
              "A parent in another project passes on no repository, components or legion label. " +
              "Without its own priority, the issue takes the nearest ancestor's priority across projects. " +
              "A move from non-P0 to inherited P0 requires the p0 scope or a broker credential that proves the moved issue's registered project controller session. " +
              "The daemon must use dispatch_token_broker with controller_p0 on for the controller to qualify."
          ),
        advances: z
          .array(z.string({ min: 1 }), { max: MAX_ISSUE_ADVANCES })
          .describe(
            "Replace this issue's own priority IDs from dispatch priorities. Keep inherited ones with --clear-advances in the CLI or an empty list in a tool call. " +
              "Count additions plus removals. For two or more changes, supply advances_revision. On ADVANCES_REVISION, read the issue before retrying."
          )
          .optional(),
        advances_revision: z
          .number()
          .describe(
            "Copy the revision from the Advances line of dispatch read --issue <KEY>. Send it with the complete advances list."
          )
          .optional(),
        expected_sequence: z
          .number({ int: true, min: 1 })
          .describe(
            "The issue's last event sequence (last_seq) from dispatch api --path '/api/v2/issues/<KEY>?exclude=artifacts'. " +
              "A fold or an ended close requires this value on the first attempt. If a fold's reply is lost, repeat the same command with the original value: " +
              "Dispatch refuses a stale fold with 409 ISSUE_CHANGED unless the request exactly repeats the issue's current fold. " +
              "If an ended close's reply is lost, read the issue and run the command again only if it is not closed: each run sends a new request_id, " +
              "so Dispatch answers a repeat of a close that took effect with 409 CLOSE_REVISION_STALE. " +
              "With include_children or unlink_children, Dispatch checks the sequence again at each step. If another writer changes the issue, Dispatch names any steps already committed. " +
              "An ordinary close writes the call's other fields first, so it cannot use a sequence. Alone the sequence changes nothing."
          )
          .optional(),
        components: componentsArgument(z).optional(),
        repo: z
          .string()
          .describe(
            "Target repository as owner/name. An empty string restores inheritance from a same-project ancestor or the project's default."
          )
          .optional(),
        due_date: z
          .string()
          .nullable()
          .optional()
          .describe(
            "Due date as YYYY-MM-DD. Past dates are accepted. Clear with --clear-due-date in the CLI or JSON null in a tool call."
          ),
        before: z
          .string()
          .describe(
            `In the CLI, move directly above this visible issue, in any project. With after, place it between the two. ${BOARD_NEIGHBOUR_REFUSAL}`
          )
          .optional(),
        after: z
          .string()
          .describe(
            "In the CLI, move directly below this visible issue, in any project. See before for the rules for both flags."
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
        "Make an issue wait for the named issues. Concurrent writes to other links are preserved. " +
        "The result lists all blockers, the keys added, and the keys already present. " +
        `On BLOCKED_BY_INPUT, check for an invalid, hidden or self-reference. The write may not leave more than ${MAX_ISSUE_BLOCKERS} blockers that you can see. ` +
        "On ISSUE_CYCLE, choose links that do not make the issue wait on itself, and whose check reads at most 1,024 issue trees. " +
        "On ISSUE_CLOSED, reopen the issue first. A refusal leaves all links unchanged. " +
        "An older server without this command leaves all links unchanged and exits 1. " +
        "To replace a blocker, add the new one before running dispatch issue blocker remove. If the cap prevents the addition, keep the old link.",
      arguments: (z) => ({
        issue: z.string().describe(ISSUE_REFERENCE),
        blocked_by: z
          .array(z.string({ min: 1 }), { min: 1, max: MAX_ISSUE_BLOCKERS })
          .describe(
            `Pass 1 to ${MAX_ISSUE_BLOCKERS} issue keys. Adding a key already linked changes nothing.`
          ),
      }),
      strict: true,
    },
    {
      name: "dispatch_issue_blocker_remove",
      order: 400,
      example: { issue: "DSP-1", blocked_by: ["DSP-2"] },
      description:
        "Remove only the named blockers. Dispatch does not check whether a removed key names an issue. Concurrent writes to other links are preserved. " +
        "The result lists all remaining blockers, the keys removed, and the keys already absent. " +
        "On ISSUE_CLOSED, reopen the issue first. A refusal leaves all links unchanged. " +
        "An older server without this command leaves all links unchanged and exits 1. " +
        "To replace a blocker, run dispatch issue blocker add before removing the old one. If the cap prevents the addition, keep the old link.",
      arguments: (z) => ({
        issue: z.string().describe(ISSUE_REFERENCE),
        blocked_by: z
          .array(z.string({ min: 1 }), { min: 1, max: MAX_ISSUE_BLOCKERS })
          .describe(
            `Pass 1 to ${MAX_ISSUE_BLOCKERS} issue keys. Removing a key not linked changes nothing.`
          ),
      }),
      strict: true,
    },
    {
      name: "dispatch_claim",
      order: 500,
      example: { issue: "DSP-1" },
      description:
        "Claim an issue before implementing it. Release it when you stop. " +
        "Dispatch records your session as the holder. Claiming or releasing does not change status. " +
        "The result says whether to use dispatch issue-update or leave the status to Legion. " +
        "On ISSUE_CLAIMED, contact the named session. If a person holds the claim, ask them on the issue instead of taking it. " +
        "On CLAIM_CONTENDED, this call applied nothing. The holder changed twice, so read the issue before retrying. " +
        "Take or release another session's claim when the registry reports it gone. " +
        `If unresponsive, wait until its last known heartbeat is more than ${ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS / 60_000} minutes old. If its last heartbeat is unknown, wait. ` +
        "Dispatch records a takeover and notifies the old holder. The holder or a person can release a claim without waiting. " +
        "The holder receives a person's answers, comments and untargeted messages directly. Messages aimed at a session or role skip that copy. " +
        "A successful mention of the holder replaces its direct copy. If that mention fails, the comment still arrives. A receipt timeout can send both copies. " +
        "Subscribe for other issue events. Following an ask delivers others' answers, hand-backs, and ask edits or resolutions that are not quiet. " +
        "It also delivers new thread comments and their edits, deletions, resolutions and reopens.",
      arguments: (z) => ({
        issue: z.string().describe(ISSUE_REFERENCE),
        release: z.boolean().describe("Release the claim instead of taking it.").optional(),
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
        `Follow an ask or comment thread from this session. ${FOLLOW_TARGET_RULE} ` +
        "Opening or replying to an ask also follows it. You get answers, replies, and edits or resolutions that notify followers. " +
        "Silent edits include later version changes while approval already waits on an agent. " +
        "Posting in a comment thread also follows it. You receive a person's replies and their edits and deletions. " +
        "Comment followers get no resolution or reopening notice just for following. " +
        "When a person resolves or reopens the thread, Dispatch notifies the session that wrote the first comment unless it left. " +
        "The issue's claim holder and routed session also get the notice. " +
        "On ASK_THREAD, pass the ask ID to --ask instead. " +
        "Subscribe to the issue with envoy_subscribe notifications.dispatch.issue.<KEY>.>",
      arguments: followTargetArguments,
      validation: followTargetValidation,
      strict: true,
    },
    {
      name: "dispatch_unfollow",
      order: 1300,
      example: { comment: "01234567-0000-4000-8000-000000000001" },
      description:
        `Unfollow an ask or comment thread from this session. ${FOLLOW_TARGET_RULE} ` +
        "This stops updates you receive as a follower. " +
        "For a comment thread, it also stops updates you receive as a document or spec writer. " +
        "Mentions of this session still reach it. Posting in the thread rejoins it. " +
        "If you hold the claim or the issue's route names you, a person's comment replies, resolutions, and reopenings still reach you. " +
        "If you hold the issue's session claim or route, you also receive a person's answer or reply to an ask. " +
        "An issue with no route or session claim sends a person's ask replies, but not answers, to its spec writers. " +
        "On ASK_THREAD, pass the ask ID to --ask instead. Use dispatch follow to rejoin.",
      arguments: followTargetArguments,
      validation: followTargetValidation,
      strict: true,
    },
  ] as const satisfies readonly DispatchToolSpec[];
