"""The names and identity numbers of the per-spec browser targets of packages/dispatch/BUILD.bazel.

A spec file `e2e/<path>.e2e.ts` runs in `//packages/dispatch:e2e_spec_<id>`, where `<id>` is
`<path>` with every character other than `a-z` and `0-9` changed to `_`. A spec of
E2E_SPEC_PARTS runs in that many targets, `e2e_spec_<id>_part_<k>`, each Playwright's `--shard`
of its rows. Each target's `e2e-shard:` tag and its records' name carry spec_number.
"""

_ID_CHARACTERS = "abcdefghijklmnopqrstuvwxyz0123456789"

_SPEC_NUMBER_SALT = {}

E2E_SPEC_PARTS = {
    "e2e/accessibility.e2e.ts": 3,
    "e2e/agent-view-history.e2e.ts": 2,
    "e2e/agent-view.e2e.ts": 2,
    "e2e/artifact-dry-run.e2e.ts": 2,
    "e2e/ask-body-today.e2e.ts": 3,
    "e2e/ask-card-rewrite.e2e.ts": 2,
    "e2e/ask-header-sweep.e2e.ts": 4,
    "e2e/bare-references.e2e.ts": 2,
    "e2e/csp.e2e.ts": 2,
    "e2e/deep-links.e2e.ts": 3,
    "e2e/editor-flush.e2e.ts": 3,
    "e2e/focus-after-landing.e2e.ts": 2,
    "e2e/foot-sweep.e2e.ts": 6,
    "e2e/held-focus.e2e.ts": 2,
    "e2e/inbox-phone.e2e.ts": 2,
    "e2e/inbox.e2e.ts": 2,
    "e2e/issue-page-d.e2e.ts": 2,
    "e2e/issue-page-dashboard.e2e.ts": 2,
    "e2e/issue-page-h.e2e.ts": 2,
    "e2e/issue-page-i.e2e.ts": 7,
    "e2e/issue-page-j.e2e.ts": 2,
    "e2e/issue-page-l.e2e.ts": 4,
    "e2e/issue-page-m.e2e.ts": 8,
    "e2e/issue-page-n-header.e2e.ts": 2,
    "e2e/issue-page-p.e2e.ts": 4,
    "e2e/issue-page-threads.e2e.ts": 5,
    "e2e/issues-table.e2e.ts": 3,
    "e2e/keyboard-agents-picker.e2e.ts": 2,
    "e2e/keyed-writes.e2e.ts": 2,
    "e2e/markdown-table-width.e2e.ts": 3,
    "e2e/phone-conversation.e2e.ts": 2,
    "e2e/priorities.e2e.ts": 5,
    "e2e/push-device.e2e.ts": 3,
    "e2e/reference-picker.e2e.ts": 2,
    "e2e/scroll-box-names.e2e.ts": 6,
    "e2e/table-controls-interactions.e2e.ts": 13,
    "e2e/table-controls.e2e.ts": 13,
    "e2e/table-controls.stub.e2e.ts": 3,
    "e2e/textarea-list-tab.e2e.ts": 2,
    "e2e/textarea-undo.e2e.ts": 11,
    "e2e/writing-surfaces.e2e.ts": 3,
}

_MEDIUM_TARGETS = {
    "e2e_spec_agent_tokens": True,
    "e2e_spec_agent_workspace": True,
    "e2e_spec_approval": True,
    "e2e_spec_ask_card_define_ends": True,
    "e2e_spec_ask_card_quote": True,
    "e2e_spec_ask_card_rewrite_instructions": True,
    "e2e_spec_board": True,
    "e2e_spec_compose_wait": True,
    "e2e_spec_conversation": True,
    "e2e_spec_document_table_edit": True,
    "e2e_spec_done": True,
    "e2e_spec_inbox_reading_pane": True,
    "e2e_spec_insert_menu_items": True,
    "e2e_spec_issue": True,
    "e2e_spec_issue_page_q": True,
    "e2e_spec_kept_edits": True,
    "e2e_spec_keyed_writes_part_2": True,
    "e2e_spec_refetch_budget": True,
    "e2e_spec_search": True,
    "e2e_spec_spec_form": True,
    "e2e_spec_task_comment_drawing": True,
    "e2e_spec_task_form": True,
    "e2e_spec_textarea_list_continue": True,
    "e2e_spec_whole_text_input": True,
}

def spec_id(path):
    """Turn the path under e2e/ into the common stem for all parts of a spec."""
    if not path.startswith("e2e/") or not path.endswith(".e2e.ts"):
        fail("%s is no spec file under e2e/" % path)
    name = path[len("e2e/"):-len(".e2e.ts")]
    return "".join([character if character in _ID_CHARACTERS else "_" for character in name.elems()])

def spec_number(path, suffix):
    """A target's identity number, 1000000 to 9999999, from its spec file and its suffix."""
    key = path + suffix
    return 1000000 + hash(key + _SPEC_NUMBER_SALT.get(key, "")) % 9000000

def spec_targets(specs):
    """Assign a unique Bazel label and browser record number to each part."""
    targets = []
    names = {}
    holders = {}
    for spec in sorted(specs):
        parts = E2E_SPEC_PARTS.get(spec, 1)
        if spec in E2E_SPEC_PARTS and parts < 2:
            fail("%s needs at least two parts in E2E_SPEC_PARTS" % spec)
        for part in range(1, parts + 1):
            suffix = "_part_%d" % part if parts > 1 else ""
            name = "e2e_spec_" + spec_id(spec) + suffix
            if name in names:
                fail("Specs %s and %s both map to %s" % (names[name], spec, name))
            names[name] = spec
            number = spec_number(spec, suffix)
            if number in holders:
                fail("%s and %s both take number %d. Add a salt in _SPEC_NUMBER_SALT." %
                     (holders[number], name, number))
            holders[number] = name
            medium = name in _MEDIUM_TARGETS
            targets.append({
                "mode": "stub" if spec.endswith(".stub.e2e.ts") else "real",
                "name": name,
                "size": "medium" if medium else "small",
                "timeout": "moderate" if medium else "short",
                "number": number,
                "spec": spec,
                "workers": 2 if parts > 1 or spec == "e2e/issue-reference-count.e2e.ts" else 1,
                "split": "%d/%d" % (part, parts) if parts > 1 else None,
            })
    for spec in E2E_SPEC_PARTS:
        if spec not in specs:
            fail("E2E_SPEC_PARTS names %s, which no per-spec target runs" % spec)
    return targets
