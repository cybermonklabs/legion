# Dispatch web app: screen-reader and offline contract

WCAG 2.2 level AA is the accessibility standard for the Dispatch web app.

## Contract line grammar

Start each contract line with `- [<id>]`. The id must match `^(sr|focus|off)-[a-z0-9-]+$` and be unique in this document. No other line starts with `- [`.

An `sr-` line names the file in backticks, with an optional symbol in backticks after it. Give the role (`status`, `alert` or `output`) and the politeness (`polite` or `assertive`). Then give the words of each state as a reference followed by a colon and a double-quoted string. Separate states with ` | `. The format is:

`[sr-<name>]` `<file>` (`<symbol>`) — role `<role>` (politeness `<politeness>`) — words from `<module>#<export>`: "<words>"

Use paths relative to `web/src`. To reference a member of an exported object, use dots, for example `<module>#<export>.<member>`. Use JSON escapes for quotes and backslashes within the words. Copy the words exactly.

For a template, put the arguments in call order in the reference, for example `features/writes/write-words.ts#offlineSurfaceText(what)`. Write each argument in the quote as `{name}`. The test substitutes the same sample value in the quote and in the function call: `time` = `"09:45"`, `n` = `2`, `band` = `"Waiting on agents"`, `key` = `"INFRA-1"`, `reason` = `"Forbidden"`, `what` = `"your answer"`, `noun` = `"answer"`, `made` = `"saved"`, `count` = `2`, `label` = `"INFRA-1 set to done"`.

An `off-` line uses `press offline: <behavior>; read offline: <result>`. A `focus-` line uses `<context> — <focus order or destination>`. Either line can use the same reference and quote format as an `sr-` line.

The inventory excludes `*.test.*`, `*.stories.*`, `*-fixture.*` and comment-only lines.

## Shell

Files: `app.tsx`, `features/shell`, `features/writes/PendingWritesIndicator.tsx`, `features/inbox/DraftsNotKept.tsx`.

The shell covers the app frame, status corner, navigation, `DeploymentResilience`, `ChordIndicator`, `ErrorBoundary`, `PendingWritesIndicator` and `DraftsNotKept`. It excludes the global command-bar and dialog overlays: `SearchPalette`, `NewIssueOffer`, `SendToAgentOffer`, `useBarScope`, `CreateIssueDialog`, `RelatedItems` and `RefPreview`.

## Inbox

Files: `features/inbox`, `features/conversation/PendingSendTurn.tsx`.

The Inbox draws `PendingSendTurn` inside agent thread rows. Test fixtures are out of scope.

## Ask card

Files: `features/ask-body`, `components/QueryError.tsx`, `components/LoadingSkeleton.tsx`, `components/CopyButton.tsx`, `components/MultiSelect.tsx`.

The four shared components also draw live regions in the other areas.

## Spec tab

Files: `features/issue/SpecToolbar.tsx`, `features/doc`, `features/writes/LandedWithoutAnswer.tsx`, `features/refs/RefPickerList.tsx`, `features/artifacts/ArtifactUpload.tsx`, `features/margin`, `features/conversation/MentionComposer.tsx`, `features/conversation/KeptDraftOffers.tsx`, `features/decision-card/DecisionCard.tsx`.

The Spec tab draws `CommentsTab`, `ThreadCard` and `MarginSheet` from `features/margin`. All modes of `MentionComposer` are in scope. Other issue tabs are out of scope: `ConversationTab`, `CollaboratorsTab`, `DecisionsPanel`, `ArtifactsTab` and `StepsTab`. The non-approval field controls in `IssueHeader` and the opt-in `IssueOutlinePage` are also out of scope.

## Focus order

## Offline write surfaces
