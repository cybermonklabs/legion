"""The check that each target taking :e2e_harness_data declares the specs it runs."""

# The commands name a spec for Playwright by a filter on its path: the file name without
# ".e2e.ts" ("cross-build.multiprocess") or with it ("e2e/visual.e2e.ts").
_SPEC_WORD_ENDINGS = [".multiprocess", ".bus", ".stub", ".e2e.ts"]

# native.existing_rules() gives a list attribute as a list or a tuple, and a select() as neither.
_SEQUENCES = ["list", "tuple"]

# The targets that take :e2e_harness_data to run a script of their own and no Playwright spec, so
# they declare none: the stub value test (e2e/stub/answers/values.ts). A spec word in their args
# still fails, since they declare no spec it could match.
_SCRIPT_ONLY = ["e2e_stub_values"]

def _name(label):
    return str(label).split(":")[-1]

def _names_a_spec(word):
    for ending in _SPEC_WORD_ENDINGS:
        if word.endswith(ending):
            return True
    return False

def check_e2e_data_consumers():
    """Fails loading when a target that takes :e2e_harness_data does not declare a spec it runs.

    :e2e_harness_data holds the harness and no spec file, so a target that takes it names its specs
    in its own data, or a change to one of them would reach none of the targets that run it. For
    every rule of the package so far (call this after the last one), each target whose data holds
    :e2e_harness_data must declare at least one spec, but a target _SCRIPT_ONLY names, and each
    spec its args name for Playwright must be one it declares.
    """
    package = native.package_name()
    for name, rule in native.existing_rules().items():
        data = rule.get("data")
        if data == None:
            continue
        if type(data) not in _SEQUENCES:
            if "e2e_harness_data" in str(data):
                fail("//%s:%s takes :e2e_harness_data inside a select(); declare it and its specs outside the select, where this check can read them" % (package, name))
            continue
        if not [entry for entry in data if str(entry).endswith(":e2e_harness_data")]:
            continue
        specs = [_name(entry) for entry in data if _name(entry).endswith(".e2e.ts")]
        if not specs and name not in _SCRIPT_ONLY:
            fail("//%s:%s takes :e2e_harness_data, which holds no spec file, and declares no spec of its own: add the specs it runs to its data" % (package, name))
        args = rule.get("args") or []
        if type(args) not in _SEQUENCES:
            fail("//%s:%s takes :e2e_harness_data with args inside a select(); write its args outside the select, where this check can read them" % (package, name))
        for arg in args:
            for word in arg.replace("'", " ").replace("\"", " ").split(" "):
                if not _names_a_spec(word):
                    continue
                if not [spec for spec in specs if word in spec]:
                    fail("//%s:%s runs %s, which no spec in its data matches; :e2e_harness_data holds no spec file, so add that spec to its data" % (package, name, word))
