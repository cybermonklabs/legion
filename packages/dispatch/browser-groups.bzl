"""The browser spec groups of packages/dispatch/BUILD.bazel."""

BROWSER_REAL_GROUPS = [
    {
        "seconds": 35,
        "specs": [
            "e2e/activity.e2e.ts",
            "e2e/reference-picker.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/address-links.e2e.ts",
            "e2e/list-item-heading.e2e.ts",
            "e2e/load-settled.e2e.ts",
            "e2e/margin-card-stack.e2e.ts",
            "e2e/model-aid-latency.e2e.ts",
            "e2e/poll-cut-role-states.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/agent-attach-file.e2e.ts",
            "e2e/install.e2e.ts",
            "e2e/issue-map.e2e.ts",
            "e2e/unread-caret-redraws.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/agent-codex-kinds.e2e.ts",
            "e2e/done.e2e.ts",
            "e2e/threads-order.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/agent-context-ring.e2e.ts",
            "e2e/inbox-drawer.e2e.ts",
            "e2e/issue-due-date.e2e.ts",
            "e2e/issue-page-n-waiting.e2e.ts",
            "e2e/keyboard-issue.e2e.ts",
            "e2e/mention-reference.e2e.ts",
            "e2e/project-default-assignee.e2e.ts",
            "e2e/resolved-priority.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/agent-list-refilling.e2e.ts",
            "e2e/prefix-links.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/agent-live-box.e2e.ts",
            "e2e/close-withdraws-asks.e2e.ts",
            "e2e/document.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/agent-live-layout.e2e.ts",
            "e2e/broadcast.e2e.ts",
            "e2e/outliner.e2e.ts",
            "e2e/poll-cut-count.e2e.ts",
            "e2e/poll-cut-drawn-read.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/agent-live-views.e2e.ts",
            "e2e/reference-cards.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/agent-name-band.e2e.ts",
            "e2e/ask-card-quote.e2e.ts",
            "e2e/build-typing.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/agent-name.e2e.ts",
            "e2e/architecture.e2e.ts",
            "e2e/inbox-threads.e2e.ts",
            "e2e/shell.e2e.ts",
            "e2e/text-typed-blocks.e2e.ts",
            "e2e/unread-caret-keys.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/agent-native-question.e2e.ts",
            "e2e/delivery-live.e2e.ts",
            "e2e/live.e2e.ts",
            "e2e/tester-dashboard-handoff-probe.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/agent-rail.e2e.ts",
            "e2e/authored-input-rules.e2e.ts",
            "e2e/autolink-backslash.e2e.ts",
            "e2e/block-places.e2e.ts",
            "e2e/inbox-view.e2e.ts",
            "e2e/reading-inbox-asks.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/agent-shell-command.e2e.ts",
            "e2e/keyed-send.e2e.ts",
            "e2e/reference-kinds.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/agent-skill-completion.e2e.ts",
            "e2e/composer-body-cap.e2e.ts",
            "e2e/coverage.e2e.ts",
            "e2e/create-issue-related.e2e.ts",
            "e2e/delivery-queued.e2e.ts",
            "e2e/going-new-issue.e2e.ts",
            "e2e/inbox-thread-type.e2e.ts",
            "e2e/labels.e2e.ts",
            "e2e/recipients-claim.e2e.ts",
            "e2e/stored-text-reading.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/agent-tokens.e2e.ts",
            "e2e/code-line-replace.e2e.ts",
            "e2e/inbox-cli.e2e.ts",
            "e2e/references.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/agent-view-settings.e2e.ts",
            "e2e/issue-page-k.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/agent-workspace-state.e2e.ts",
            "e2e/issue-page-g.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/agent-workspace.e2e.ts",
            "e2e/going-bar.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/agents-groups.e2e.ts",
            "e2e/live-socket.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/agents-search.e2e.ts",
            "e2e/claim-refilling.e2e.ts",
            "e2e/collaborators.e2e.ts",
            "e2e/decision-records.e2e.ts",
            "e2e/delivery-groups.e2e.ts",
            "e2e/going-handoff.e2e.ts",
            "e2e/held-sends.e2e.ts",
            "e2e/pinned-review-events.e2e.ts",
            "e2e/reading-answers.e2e.ts",
            "e2e/reading-pages.e2e.ts",
            "e2e/reference-copy.e2e.ts",
            "e2e/signins.e2e.ts",
            "e2e/smoke.e2e.ts",
            "e2e/task-items.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/agents-window.e2e.ts",
            "e2e/broker-approval.e2e.ts",
            "e2e/btw.e2e.ts",
            "e2e/create-document-refusals.e2e.ts",
            "e2e/create-document.e2e.ts",
            "e2e/github-checks.e2e.ts",
            "e2e/inbox-quoted-range.e2e.ts",
            "e2e/inbox-turn-heads.e2e.ts",
            "e2e/keyboard-document.e2e.ts",
            "e2e/machine-logins-person-pod.e2e.ts",
            "e2e/message-agent.e2e.ts",
            "e2e/nav.e2e.ts",
            "e2e/pipeline.e2e.ts",
            "e2e/reading-broadcasts.e2e.ts",
            "e2e/reference-citations.e2e.ts",
            "e2e/reference-link-marks.e2e.ts",
            "e2e/typed-blocks.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/agents.e2e.ts",
            "e2e/reading-agents.e2e.ts",
        ],
    },
    {
        "seconds": 30,
        "specs": [
            "e2e/anchors.e2e.ts",
            "e2e/architecture-sources.e2e.ts",
            "e2e/ask-part-references.e2e.ts",
            "e2e/credential-expired.e2e.ts",
            "e2e/going-key-forms.e2e.ts",
            "e2e/going-operators.e2e.ts",
            "e2e/handoffs.e2e.ts",
            "e2e/hover-preview.e2e.ts",
            "e2e/issue-page-n-dialog-return.e2e.ts",
            "e2e/machines.e2e.ts",
            "e2e/margin-order.e2e.ts",
            "e2e/picture-link-click.e2e.ts",
            "e2e/plain-http-origin.e2e.ts",
            "e2e/polish.e2e.ts",
            "e2e/popover-escape.e2e.ts",
            "e2e/typed-block-content-rule.e2e.ts",
            "e2e/unread-caret-remote.e2e.ts",
            "e2e/workspace.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/answers.e2e.ts",
            "e2e/parent-status-choice.e2e.ts",
            "e2e/pictures.e2e.ts",
            "e2e/textarea-undo-reveal.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/approval.e2e.ts",
            "e2e/result-commit.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/artifacts.e2e.ts",
            "e2e/reading-inbox-threads.e2e.ts",
            "e2e/search.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/ask-answer-area.e2e.ts",
            "e2e/inbox-stability.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/ask-back-one-press.e2e.ts",
            "e2e/issue-page-g-view.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/ask-blocks-paste.e2e.ts",
            "e2e/heavy-streamed-turn.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/ask-blocks.e2e.ts",
            "e2e/poll-cut-quiet-tab.e2e.ts",
            "e2e/settings.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/ask-card-define-ends.e2e.ts",
            "e2e/delivery.e2e.ts",
            "e2e/keyboard.e2e.ts",
            "e2e/table-paste-undo.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/ask-card-define.e2e.ts",
            "e2e/phone-landing.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/ask-card-hidden-refresh.e2e.ts",
            "e2e/compose-wait.e2e.ts",
            "e2e/reset.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/ask-card-menu.e2e.ts",
            "e2e/inbox-thread-order.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/ask-concurrent-edit.e2e.ts",
            "e2e/textarea-list-controls.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/asked-of-cli.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/asked-of.e2e.ts",
            "e2e/editor-paste.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/attention.e2e.ts",
            "e2e/failed-room.e2e.ts",
            "e2e/keyboard-agents-pin.e2e.ts",
            "e2e/reference-status.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/attribution-move.e2e.ts",
            "e2e/inbox-pane-scroll.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/block-references.e2e.ts",
            "e2e/document-table-edit.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/board-roots.e2e.ts",
            "e2e/capture-editor-frames.e2e.ts",
            "e2e/check-state-line.e2e.ts",
            "e2e/comment-edit-changed.e2e.ts",
            "e2e/conversation-page-boundary.e2e.ts",
            "e2e/spec-suggestion-decoration.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/board.e2e.ts",
            "e2e/document-table.e2e.ts",
            "e2e/issue-page-switch.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/claim-unresponsive.e2e.ts",
            "e2e/issue-dashboard-today.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/claim.e2e.ts",
            "e2e/closed-issue-posting.e2e.ts",
            "e2e/margin-composer-hold.e2e.ts",
            "e2e/poll-cut-fresh.e2e.ts",
            "e2e/textarea-list-tab-selection.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/code-highlighting.e2e.ts",
            "e2e/inbox-thread-error.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/collab-cursor.e2e.ts",
            "e2e/mermaid.e2e.ts",
            "e2e/threads.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/conversation-refresh-retention.e2e.ts",
            "e2e/copy-selected-cells.e2e.ts",
            "e2e/create-issue-decision-claim.e2e.ts",
            "e2e/decision-change-key.e2e.ts",
            "e2e/inbox-dismissed-scale.e2e.ts",
            "e2e/kept-edits.e2e.ts",
            "e2e/labels-escape-focus.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/conversation.e2e.ts",
            "e2e/emptied-task-item.e2e.ts",
            "e2e/inbox-compose.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/decisions-view-defect-one.e2e.ts",
            "e2e/doc.e2e.ts",
            "e2e/project.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/define-fold-anchor-key.e2e.ts",
            "e2e/define-press.e2e.ts",
            "e2e/delivery-kept-role.e2e.ts",
            "e2e/tester-shell-more-probe.e2e.ts",
            "e2e/textarea-list-continue.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/dialog-owned-panel-focus.e2e.ts",
            "e2e/directive-like-text.e2e.ts",
            "e2e/doc-links.e2e.ts",
            "e2e/doc-reload-line.e2e.ts",
            "e2e/post-corrections.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/document-and-comment-read-alike.e2e.ts",
            "e2e/document-delete-refused-typing.e2e.ts",
            "e2e/document-delete.e2e.ts",
            "e2e/inbox-decline.e2e.ts",
            "e2e/refresh-freshness.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/document-picture.e2e.ts",
            "e2e/document-way-back.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/download-names.e2e.ts",
            "e2e/machine-login.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/email-links.e2e.ts",
            "e2e/issue.e2e.ts",
            "e2e/verification.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/file-views-base.e2e.ts",
            "e2e/github-snippet-places.e2e.ts",
            "e2e/writes.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/followers.e2e.ts",
            "e2e/tester-details-history-chord-probe.e2e.ts",
            "e2e/tester-details-subscribers-probe.e2e.ts",
            "e2e/tester-held-compose-reveal-probe.e2e.ts",
            "e2e/tester-held-reply-preference-probe.e2e.ts",
            "e2e/tester-late-cross-issue-probe.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/gated-step-approvals.e2e.ts",
            "e2e/offline-edits.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/graph-store.e2e.ts",
            "e2e/issue-page-q.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/header-only-table.e2e.ts",
            "e2e/inbox-reply-focus.e2e.ts",
            "e2e/insert-menu-items.e2e.ts",
            "e2e/paste-recovery.e2e.ts",
            "e2e/served-addresses.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/inbox-answer-dismisses.e2e.ts",
            "e2e/inbox-thread-pane.e2e.ts",
            "e2e/keyboard-inbox.e2e.ts",
            "e2e/keyboard-palette.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/inbox-answer-stays.e2e.ts",
            "e2e/keyboard-session-pickers.e2e.ts",
            "e2e/progress.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/inbox-approval-message.e2e.ts",
            "e2e/inbox-reading-pane.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/inbox-dismiss.e2e.ts",
            "e2e/inbox-range-select.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/inbox-dismissed-window.e2e.ts",
            "e2e/reading-conversation.e2e.ts",
            "e2e/reference-naming.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/inbox-mark-all.e2e.ts",
            "e2e/reference-titles.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/inbox-read-state.e2e.ts",
            "e2e/poll-cut-roster.e2e.ts",
            "e2e/poll-cut-session-counts.e2e.ts",
            "e2e/priority-description.e2e.ts",
            "e2e/selection-in-view-boxes.e2e.ts",
            "e2e/signin-next.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/issue-page-v.e2e.ts",
            "e2e/margin-thread-reply.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/judged-grant.e2e.ts",
            "e2e/steps.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/keyboard-agents.e2e.ts",
            "e2e/layout.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/legion.e2e.ts",
            "e2e/span-escape.e2e.ts",
            "e2e/subject-extent.e2e.ts",
            "e2e/sublist-kept.e2e.ts",
            "e2e/table-alignment-loaders.e2e.ts",
            "e2e/tester-details-collaborators-address-probe.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/list-tab.e2e.ts",
            "e2e/reading-documents.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/margin-kind-switch.e2e.ts",
            "e2e/margin.e2e.ts",
            "e2e/writer-spelling.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/mention-composer.e2e.ts",
            "e2e/reading-references.e2e.ts",
            "e2e/rich-list-tab.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/overlapping-marks.e2e.ts",
            "e2e/spec-form.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/phone.e2e.ts",
            "e2e/refetch-budget.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/task-comment-drawing.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/task-form.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/tester-askback-remount-probe.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/whole-text-input.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/scroll-box-names.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/search-tiers.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/selection-bar-place.e2e.ts",
        ],
    },
]

BROWSER_STUB_GROUPS = [
    {
        "seconds": 35,
        "specs": [
            "e2e/agent-name.stub.e2e.ts",
            "e2e/hover-preview.stub.e2e.ts",
            "e2e/inbox-threads.stub.e2e.ts",
            "e2e/keyboard-issue.stub.e2e.ts",
            "e2e/keyboard.stub.e2e.ts",
            "e2e/machines.stub.e2e.ts",
            "e2e/nav.stub.e2e.ts",
            "e2e/plan-tab.stub.e2e.ts",
            "e2e/project.stub.e2e.ts",
            "e2e/search.stub.e2e.ts",
            "e2e/shell.stub.e2e.ts",
        ],
    },
    {
        "seconds": 12,
        "specs": [
            "e2e/external-links.stub.e2e.ts",
            "e2e/inbox-approval-layout.stub.e2e.ts",
            "e2e/inbox-drawer.stub.e2e.ts",
            "e2e/layout-measure.stub.e2e.ts",
            "e2e/layout.stub.e2e.ts",
            "e2e/text-typed-blocks.stub.e2e.ts",
            "e2e/threads-order.stub.e2e.ts",
            "e2e/unknown-directive.stub.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/inbox-grouping.stub.e2e.ts",
            "e2e/inbox-reading-pane.stub.e2e.ts",
            "e2e/inbox-view.stub.e2e.ts",
            "e2e/layout-measure-column.stub.e2e.ts",
            "e2e/priority-description.stub.e2e.ts",
            "e2e/priority-work-many.stub.e2e.ts",
            "e2e/smoke.stub.e2e.ts",
        ],
    },
    {
        "seconds": 35,
        "specs": [
            "e2e/inbox-search.stub.e2e.ts",
            "e2e/issue-header-layout.stub.e2e.ts",
            "e2e/keyboard-inbox.stub.e2e.ts",
            "e2e/keyboard-palette.stub.e2e.ts",
            "e2e/spec-primary.stub.e2e.ts",
        ],
    },
]

BROWSER_SPLIT_SPECS = {
    "e2e/accessibility.e2e.ts": {
        "parts": 3,
        "seconds": 105,
    },
    "e2e/agent-view-history.e2e.ts": {
        "parts": 2,
        "seconds": 57,
    },
    "e2e/agent-view.e2e.ts": {
        "parts": 2,
        "seconds": 39,
    },
    "e2e/artifact-dry-run.e2e.ts": {
        "parts": 2,
        "seconds": 70,
    },
    "e2e/ask-body-today.e2e.ts": {
        "parts": 3,
        "seconds": 96,
    },
    "e2e/ask-card-rewrite.e2e.ts": {
        "parts": 2,
        "seconds": 48,
    },
    "e2e/ask-header-sweep.e2e.ts": {
        "parts": 4,
        "seconds": 112,
    },
    "e2e/bare-references.e2e.ts": {
        "parts": 2,
        "seconds": 70,
    },
    "e2e/concurrent-witness.e2e.ts": {
        "parts": 21,
        "seconds": 718,
    },
    "e2e/csp.e2e.ts": {
        "parts": 2,
        "seconds": 51,
    },
    "e2e/deep-links.e2e.ts": {
        "parts": 3,
        "seconds": 92,
    },
    "e2e/foot-sweep.e2e.ts": {
        "parts": 6,
        "seconds": 178,
    },
    "e2e/inbox-phone.e2e.ts": {
        "parts": 2,
        "seconds": 43,
    },
    "e2e/inbox.e2e.ts": {
        "parts": 2,
        "seconds": 37,
    },
    "e2e/issue-page-d.e2e.ts": {
        "parts": 2,
        "seconds": 57,
    },
    "e2e/issue-page-dashboard.e2e.ts": {
        "parts": 2,
        "seconds": 37,
    },
    "e2e/issue-page-h.e2e.ts": {
        "parts": 2,
        "seconds": 56,
    },
    "e2e/issue-page-i.e2e.ts": {
        "parts": 7,
        "seconds": 215,
    },
    "e2e/issue-page-j.e2e.ts": {
        "parts": 2,
        "seconds": 62,
    },
    "e2e/issue-page-l.e2e.ts": {
        "parts": 4,
        "seconds": 133,
    },
    "e2e/issue-page-m.e2e.ts": {
        "parts": 8,
        "seconds": 247,
    },
    "e2e/issue-page-n-header.e2e.ts": {
        "parts": 2,
        "seconds": 39,
    },
    "e2e/issue-page-p.e2e.ts": {
        "parts": 4,
        "seconds": 139,
    },
    "e2e/issue-page-threads.e2e.ts": {
        "parts": 5,
        "seconds": 150,
    },
    "e2e/issues-table.e2e.ts": {
        "parts": 3,
        "seconds": 94,
    },
    "e2e/keyboard-agents-picker.e2e.ts": {
        "parts": 2,
        "seconds": 36,
    },
    "e2e/keyed-writes.e2e.ts": {
        "parts": 2,
        "seconds": 60,
    },
    "e2e/layout-rule.stub.e2e.ts": {
        "parts": 26,
        "seconds": 885,
    },
    "e2e/markdown-table-width.e2e.ts": {
        "parts": 5,
        "seconds": 156,
    },
    "e2e/phone-conversation.e2e.ts": {
        "parts": 2,
        "seconds": 49,
    },
    "e2e/priorities.e2e.ts": {
        "parts": 5,
        "seconds": 148,
    },
    "e2e/table-controls-interactions.e2e.ts": {
        "parts": 13,
        "seconds": 455,
    },
    "e2e/table-controls.e2e.ts": {
        "parts": 13,
        "seconds": 429,
    },
    "e2e/table-controls.stub.e2e.ts": {
        "parts": 4,
        "seconds": 113,
    },
    "e2e/textarea-list-tab.e2e.ts": {
        "parts": 2,
        "seconds": 43,
    },
    "e2e/textarea-undo.e2e.ts": {
        "parts": 11,
        "seconds": 379,
    },
    "e2e/writing-surfaces.e2e.ts": {
        "parts": 3,
        "seconds": 76,
    },
}
