"""The index of every target of this package that runs a browser spec, and of every spec file.

`e2e_population()` reads the rules the BUILD file has already made (`native.existing_rules()`), so
a target's entry is the target: its spec files are the ones its own data and args name, and a spec
dropped from a target leaves the index with no target for that spec, which `population_test`
fails. It writes `e2e_population.json`:

    {"targets": [{"label", "tags", "stack", "projects", "specs"}],
     "specs":   [{"spec", "targets", "reason"}]}

`tags` are the identity tags alone (`e2e-lane:`, `e2e-shard:`, `e2e-project:`), the identity
`.github/scripts/ci-targets/targets.py` reads; `stack` is `real` or `stub`; `projects` are the
Playwright projects the target's command selects; `specs` and `spec` are paths under this package.
A spec file no CI target runs carries the reason it does not, and no target.
"""

# A target is a browser target when its data holds one of these: the step targets take the whole
# harness, and a group target takes the runner that starts a lane's projects. Both reach
# :e2e_data, the label targets.py reads as a Playwright target.
_BROWSER_DATA = [
    "e2e_harness_data",
    "e2e_group_command",
]

# A target whose data holds one of these runs the Dispatch server, so its rows are real-stack;
# every other browser target serves the built web app alone.
_REAL_STACK_DATA = [
    "dispatch_e2e_binaries",
    "dispatch_e2e_verified_github_binaries",
]

_IDENTITY_TAGS = [
    "e2e-lane:",
    "e2e-project:",
    "e2e-shard:",
]

# The projects each lane runs, by stack, as .github/scripts/dispatch-browser-shard-suite.sh
# selects them: its `case $lane` lists, split by the rule that a `--project=stub*` is the stub
# stack's and every other project the real stack's. e2e/__tests__/population.test.ts holds this
# table to that script, so the two cannot drift. A target that passes the script `--projects`
# runs that list in the lane's place, split by the same rule.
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
        "stub": [
            "stub",
            "stub-phone",
            "stub-layout",
            "stub-webkit",
            "stub-webkit-iphone",
            "stub-firefox",
        ],
    },
    "pull-request": {
        "real": [
            "chromium",
            "iphone",
        ],
        "stub": [
            "stub",
            "stub-phone",
            "stub-layout",
        ],
    },
}

# The step targets whose own command names no project, each with the projects it runs and the
# runner that selects them. population.test.ts reads each runner and holds the entry to the
# projects that runner names, so a runner that changes its projects fails the test.
_STEP_PROJECTS = {
    "e2e_ask_card": {
        "projects": ["chromium", "iphone"],
        "runner": "package.json script e2e:ask-card:run",
    },
    "e2e_cross_build_first_rollout": {
        "projects": ["chromium"],
        "runner": "package.json script e2e:multiprocess:run",
    },
    "e2e_cross_build_previous": {
        "projects": ["chromium"],
        "runner": "package.json script e2e:multiprocess:run",
    },
    "e2e_embedder": {
        "projects": ["chromium"],
        "runner": "package.json script e2e:embedder:run",
    },
    "e2e_multiprocess": {
        "projects": ["chromium"],
        "runner": "package.json script e2e:multiprocess:run",
    },
    "e2e_multiprocess_witness": {
        "projects": ["chromium"],
        "runner": "package.json script e2e:multiprocess:run",
    },
    "e2e_verified_github": {
        "projects": ["chromium"],
        "runner": "e2e/verified-github-run.sh",
    },
    "e2e_visual": {
        "projects": ["visual", "visual-phone"],
        "runner": "e2e/visual-run.sh",
    },
}

_SEQUENCES = ["list", "tuple"]

def _name(label):
    return str(label).split(":")[-1]

def _words(args):
    """Every word of args, each shell quote dropped: a target's command reaches Bazel as words,
    and a `bash -c` script is one word holding several."""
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
    doc = "Writes the population index this package's macro computed at load time.",
)

def _projects_of(name, tags, words):
    """The Playwright projects the target's command selects: its identity project, the lane and
    stack its suite runner takes (or the runner's `--projects` list, in the lane's place), the
    `--project=` words of its own command, or its entry in _STEP_PROJECTS. A target whose projects
    none of these gives fails loading, since an index that guessed them would be read as measured."""
    for tag in tags:
        if tag.startswith("e2e-project:"):
            return [tag[len("e2e-project:"):]]
    lanes = [word for word in words if word in _LANE_PROJECTS]
    stacks = [word for word in words if word in ["real", "stub"]]
    listed = [words[index + 1] for index, word in enumerate(words[:-1]) if word == "--projects"]
    if lanes and stacks and listed:
        stub = stacks[0] == "stub"
        return [
            project
            for project in listed[0].split(",")
            if project.startswith("stub") == stub
        ]
    if lanes and stacks:
        return _LANE_PROJECTS[lanes[0]][stacks[0]]
    named = [word[len("--project="):] for word in words if word.startswith("--project=")]
    if named:
        # A command that runs Playwright several times names its project in each run.
        return {project: True for project in named}.keys()
    step = _STEP_PROJECTS.get(name)
    if step:
        return step["projects"]
    fail(("//%s:%s runs browser specs and its command names no Playwright project: add it to " +
          "_STEP_PROJECTS in e2e/population.bzl with the projects its runner selects") %
         (native.package_name(), name))

def _entry(name, rule_attributes):
    data = rule_attributes.get("data")
    if data == None:
        return None
    if type(data) not in _SEQUENCES:
        # A select() hides its labels until analysis, so the index cannot tell whether the target
        # runs browser specs, nor which: one that names a browser data label is refused rather
        # than left out of the index and of :e2e_all without a word.
        if [entry for entry in _BROWSER_DATA if entry in str(data)]:
            fail(("//%s:%s takes its browser data inside a select(); write it outside the " +
                  "select(), where the population index can read the specs it names") %
                 (native.package_name(), name))
        return None
    names = [_name(entry) for entry in data]
    if not [entry for entry in names if entry in _BROWSER_DATA]:
        return None
    args = rule_attributes.get("args") or []
    if type(args) not in _SEQUENCES:
        fail(("//%s:%s runs browser specs with its args inside a select(); write them outside it, " +
              "where the population index can read the specs they name") % (native.package_name(), name))
    words = _words(args)
    specs = {}
    for entry in names + words:
        if entry.endswith(".e2e.ts"):
            specs[entry] = True
    tags = [tag for tag in (rule_attributes.get("tags") or []) if [prefix for prefix in _IDENTITY_TAGS if tag.startswith(prefix)]]
    return {
        "label": "//%s:%s" % (native.package_name(), name),
        "projects": _projects_of(name, tags, words),
        "specs": sorted(specs.keys()),
        "stack": "real" if [entry for entry in names if entry in _REAL_STACK_DATA] else "stub",
        "tags": sorted(tags),
    }

def e2e_population(name, specs, on_demand):
    """The population index of this package, and :e2e_all over every target in it.

    Call it after every browser target of the package, as the last macro of the BUILD file: it
    reads the rules made so far.

    Args:
      name: the index target; it writes <name>.json.
      specs: every browser spec file of the package, as paths under it.
      on_demand: for each spec file no CI target runs, the reason it runs on demand.
    """
    entries = []
    for target, rule_attributes in native.existing_rules().items():
        entry = _entry(target, rule_attributes)
        if entry:
            entries.append(entry)
    entries = sorted(entries, key = lambda entry: entry["label"])
    targets_of = {spec: [] for spec in specs}
    for entry in entries:
        for spec in entry["specs"]:
            if spec not in targets_of:
                fail("//%s:%s runs %s, which is no spec file of this package" % (native.package_name(), entry["label"], spec))
            targets_of[spec].append(entry["label"])
    spec_entries = []
    for spec in sorted(specs):
        reason = on_demand.get(spec)

        # A spec that no target runs and that names no reason is in the index with neither, which
        # population_test fails and names: the index stays readable, so the fault is one test's
        # line rather than a package that will not load.
        if targets_of[spec] and reason:
            fail("%s runs in %s and e2e_population also names it on-demand: drop its reason" % (spec, ", ".join(targets_of[spec])))
        spec_entries.append({
            "reason": reason,
            "spec": spec,
            "targets": targets_of[spec],
        })
    _index_file(
        name = name,
        index = json.encode_indent(
            {"specs": spec_entries, "targets": entries},
            indent = "  ",
        ),
        testonly = True,
        visibility = ["//visibility:public"],
    )
    native.test_suite(
        name = "e2e_all",
        tests = [entry["label"] for entry in entries],
    )
