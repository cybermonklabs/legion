"""The index of every target of this package that runs a browser spec, and of every spec file.

`e2e_population()` reads the rules the BUILD file has already made (`native.existing_rules()`), so
a target's entry is the target: its spec files are the ones its own data and args name, and the
ones of the import closure it takes as its overlay. It writes `<name>.json`:

    {"targets":   [{"label", "tags", "stack", "projects", "specs"}],
     "discovery": [label],
     "specs":     [{"spec", "targets", "reason"}]}

`tags` are the identity tags (`e2e-lane:`, `e2e-shard:`, `e2e-project:`); `stack` is `real` or
`stub`; `projects` are the Playwright projects the target's command selects; `specs` and `spec`
are paths under this package. `discovery` names the targets that list spec files and run none: such
a target is in no other list, so it counts for no project and covers no spec file, whatever its
data holds. A spec file that no target runs carries the reason, and no target.
`spec_targets_test` fails on a spec with neither, so a spec dropped from every target is named.
"""

_BROWSER_DATA = [
    "e2e_group_command",
    "e2e_harness_data",
    "e2e_stub_command",
]

_REAL_STACK_DATA = [
    "dispatch_e2e_binaries",
    "dispatch_e2e_verified_github_binaries",
]

_IDENTITY_TAGS = [
    "e2e-lane:",
    "e2e-project:",
    "e2e-shard:",
]

FULL_STUB_PROJECTS = [
    "stub",
    "stub-phone",
]

_LANE_PROJECTS = {
    "full": {
        "real": [
            "chromium",
            "iphone",
            "webkit",
            "webkit-iphone",
            "firefox",
            "firefox-download-navigation",
            "chromium-plain-http",
            "chromium-plain-http-sign-out",
        ],
        "stub": FULL_STUB_PROJECTS,
    },
}

_RUNNER_PROJECTS = {
    "e2e/cross-build-run.sh": ["chromium"],
    "e2e/going-agent-background-ci.sh": ["chromium"],
    "e2e/going-agent-fast-tier-ci.sh": ["chromium"],
    "e2e/going-agent-place-ci.sh": ["chromium"],
    "e2e/going-card-ci.sh": ["chromium"],
    "e2e/going-card-row-ci.sh": [
        "chromium",
        "iphone",
    ],
    "e2e/going-carry-ci.sh": ["chromium"],
    "e2e/going-choices-ci.sh": ["chromium"],
    "e2e/going-follow-ci.sh": [
        "chromium",
        "iphone",
    ],
    "e2e/going-history-ci.sh": [
        "chromium",
        "iphone",
    ],
    "e2e/going-kept-ci.sh": [
        "chromium",
        "iphone",
    ],
    "e2e/going-line-ci.sh": ["chromium"],
    "e2e/going-page-parts-ci.sh": [
        "chromium",
        "iphone",
    ],
    "e2e/going-phone-ci.sh": [
        "chromium",
        "iphone",
    ],
    "e2e/going-plan-split-ci.sh": ["chromium"],
    "e2e/going-reopen-ci.sh": ["chromium"],
    "e2e/going-stop-ci.sh": [
        "chromium",
        "iphone",
    ],
    "e2e/going-stop-id-ci.sh": ["chromium"],
    "e2e/going-turns-ci.sh": [
        "chromium",
        "iphone",
    ],
    "e2e/going-wait-ci.sh": ["chromium"],
    "e2e/multiprocess-run.sh": ["chromium"],
    "e2e/multiprocess-witness-run.sh": ["chromium"],
    "e2e/sealed-browser-run.sh": ["chromium"],
    "e2e/visual-sandbox.sh": [
        "visual",
        "visual-phone",
    ],
}

_SEQUENCES = [
    "list",
    "tuple",
]

def _name(label):
    return str(label).split(":")[-1]

def _words(args):
    """Every word of args, each shell quote dropped."""
    words = []
    for arg in args:
        for word in arg.replace("'", " ").replace("\"", " ").split(" "):
            if word:
                words.append(word)
    return words

def _index_file_impl(ctx):
    out = ctx.actions.declare_file(ctx.label.name + ".json")
    ctx.actions.write(out, ctx.attr.index + "\n")
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles(files = [out]))]

_index_file = rule(
    implementation = _index_file_impl,
    attrs = {"index": attr.string(mandatory = True)},
    doc = "Writes the population index that e2e_population computed at load time.",
)

def _projects_of(name, tags, words):
    """The Playwright projects the target's command selects: its `e2e-project:` tag, the lane of
    its `e2e-lane:` tag with the stack its command names, the `--project=` words of its command, or
    its runner's entry in _RUNNER_PROJECTS. A target that none of these gives fails loading."""
    for tag in tags:
        if tag.startswith("e2e-project:"):
            return [tag[len("e2e-project:"):]]
    lanes = [tag[len("e2e-lane:"):] for tag in tags if tag.startswith("e2e-lane:")]
    stacks = [word for word in words if word in ["real", "stub"]]
    if lanes and stacks:
        if lanes[0] not in _LANE_PROJECTS:
            fail("//%s:%s carries e2e-lane:%s, a lane _LANE_PROJECTS in e2e/population.bzl does not hold" %
                 (native.package_name(), name, lanes[0]))
        return _LANE_PROJECTS[lanes[0]][stacks[0]]
    named = [word[len("--project="):] for word in words if word.startswith("--project=")]
    if named:
        return list({project: True for project in named}.keys())
    for word in words:
        if word in _RUNNER_PROJECTS:
            return _RUNNER_PROJECTS[word]
    fail(("//%s:%s runs browser specs and names no Playwright project: give it an e2e-project: " +
          "tag, or add its runner to _RUNNER_PROJECTS in e2e/population.bzl") %
         (native.package_name(), name))

def _closures(rules):
    """The browser spec files of each import closure that holds any, by the closure's name.

    A browser spec group's closure is an e2e_group_closure; e2e_import_closure is the web unit
    shards' and the rig's runtime check, and holds a browser spec only if one is given to it."""
    closures = {}
    for name, attributes in rules.items():
        if attributes["kind"] in ["e2e_group_closure", "e2e_import_closure"]:
            specs = [_name(spec) for spec in attributes["specs"] if _name(spec).endswith(".e2e.ts")]
            if specs:
                closures[name] = specs
    return closures

def _entry(name, attributes, closures):
    data = attributes.get("data")
    if data == None:
        return None
    if type(data) not in _SEQUENCES:
        if [entry for entry in _BROWSER_DATA + closures.keys() if entry in str(data)]:
            fail("//%s:%s takes its browser data inside a select(), where the population index cannot read it" %
                 (native.package_name(), name))
        return None
    names = [_name(entry) for entry in data]
    closure_specs = [spec for entry in names for spec in closures.get(entry, [])]
    if not closure_specs and not [entry for entry in names if entry in _BROWSER_DATA]:
        return None
    args = attributes.get("args") or []
    if type(args) not in _SEQUENCES:
        fail("//%s:%s runs browser specs with its args inside a select(), where the population index cannot read them" %
             (native.package_name(), name))
    words = _words(args)
    specs = {entry: True for entry in names + words + closure_specs if entry.endswith(".e2e.ts")}
    tags = [
        tag
        for tag in (attributes.get("tags") or [])
        if [prefix for prefix in _IDENTITY_TAGS if tag.startswith(prefix)]
    ]
    return {
        "label": "//%s:%s" % (native.package_name(), name),
        "projects": _projects_of(name, tags, words),
        "specs": sorted(specs.keys()),
        "stack": "real" if [entry for entry in names if entry in _REAL_STACK_DATA] else "stub",
        "tags": sorted(tags),
    }

def e2e_population(name, specs, on_demand, discovery):
    """The population index of this package, and :e2e_all over every target that runs a spec.

    Call it after every browser target of the package: it reads the rules made so far.

    Args:
      name: the index target; it writes <name>.json.
      specs: every browser spec file of the package, as paths under it.
      on_demand: for each spec file no target runs, the reason it runs on demand.
      discovery: the targets that take browser data to list spec files, and run none.
    """
    rules = native.existing_rules()
    for target in discovery:
        if target not in rules:
            fail("e2e_population names %s in discovery, which is no target of //%s" % (target, native.package_name()))
    closures = _closures(rules)
    entries = []
    for target, attributes in rules.items():
        if target in discovery:
            continue
        entry = _entry(target, attributes, closures)
        if entry:
            entries.append(entry)
    entries = sorted(entries, key = lambda entry: entry["label"])
    targets_of = {spec: [] for spec in specs}
    for entry in entries:
        for spec in entry["specs"]:
            if spec not in targets_of:
                fail("%s runs %s, which is no spec file of //%s" % (entry["label"], spec, native.package_name()))
            targets_of[spec].append(entry["label"])
    for spec in on_demand:
        if spec not in targets_of:
            fail("e2e_population names %s on demand, which is no spec file of //%s" % (spec, native.package_name()))
        if targets_of[spec]:
            fail("%s runs in %s and e2e_population also names it on demand: drop its reason" %
                 (spec, ", ".join(targets_of[spec])))
    _index_file(
        name = name,
        index = json.encode_indent(
            {
                "discovery": ["//%s:%s" % (native.package_name(), target) for target in sorted(discovery)],
                "specs": [
                    {
                        "reason": on_demand.get(spec),
                        "spec": spec,
                        "targets": targets_of[spec],
                    }
                    for spec in sorted(specs)
                ],
                "targets": entries,
            },
            indent = "  ",
        ),
        testonly = True,
        visibility = ["//visibility:public"],
    )
    native.test_suite(
        name = "e2e_all",
        tests = [entry["label"] for entry in entries],
    )
