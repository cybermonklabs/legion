#!/usr/bin/env python3
"""Check that failed-target attribution includes local inputs of MODULE.bazel repository rules."""
import ast
from pathlib import Path
import sys


class InputError(ValueError):
    pass


def assignments(tree):
    return {target.id: node.value for node in tree.body if isinstance(node, ast.Assign)
            for target in node.targets if isinstance(target, ast.Name)}


def literal(node, values):
    if isinstance(node, ast.Name) and node.id in values:
        return literal(values[node.id], values)
    if isinstance(node, ast.Call) and isinstance(node.func, ast.Name) and node.func.id == "Label" and len(node.args) == 1:
        return literal(node.args[0], values)
    try:
        return ast.literal_eval(node)
    except (ValueError, TypeError) as error:
        raise InputError(f"cannot resolve label value at line {getattr(node, 'lineno', '?')}") from error


def label(value, package):
    if not value:
        return None
    if not isinstance(value, str):
        raise InputError(f"label is not a string: {value!r}")
    value = value[2:] if value.startswith("@@//") else value[1:] if value.startswith("@//") else value
    if value.startswith("@"):  # No file of this checkout.
        return None
    if not value.startswith("//"):
        value = "//" + package + (value if value.startswith(":") else ":" + value)
    if ":" not in value:
        value += ":" + value.rsplit("/", 1)[-1]
    return value


def path_of(value):
    if not value.startswith("//") or ":" not in value:
        raise InputError(f"repository rule source is not a local file label: {value}")
    package, name = value[2:].split(":", 1)
    return Path(package) / name


def label_values(kind, value):
    if value is None:
        return []
    if kind == "label":
        return [value]
    if kind == "label_list" and isinstance(value, (list, tuple)):
        return value
    if kind == "label_keyed_string_dict" and isinstance(value, dict):
        return list(value)
    raise InputError(f"unsupported {kind} value: {value!r}")


def required_inputs(root):
    module = ast.parse((root / "MODULE.bazel").read_text())
    module_values = assignments(module)
    bindings = {}
    for name, value in module_values.items():
        if isinstance(value, ast.Call) and getattr(value.func, "id", None) == "use_repo_rule":
            if len(value.args) != 2:
                raise InputError(f"{name}: use_repo_rule must name its source and symbol")
            bindings[name] = tuple(literal(arg, module_values) for arg in value.args)
    if not bindings:
        raise InputError("MODULE.bazel names no use_repo_rule call; no repository inputs were checked")
    direct, dependencies, schemas = {}, {}, {}
    for node in module.body:
        call = node.value if isinstance(node, ast.Expr) and isinstance(node.value, ast.Call) else None
        if call is None or getattr(call.func, "id", None) not in bindings:
            continue
        source, symbol = bindings[call.func.id]
        source = label(source, "")
        if source is None:
            raise InputError("a repository rule's declaration must be a local file")
        if (source, symbol) not in schemas:
            path = path_of(source)
            definitions = assignments(ast.parse((root / path).read_text()))
            rule = definitions.get(symbol)
            if not isinstance(rule, ast.Call) or getattr(rule.func, "id", None) != "repository_rule":
                raise InputError(f"{source}: {symbol} is not a repository_rule declaration")
            attrs = next((keyword.value for keyword in rule.keywords if keyword.arg == "attrs"), None)
            if not isinstance(attrs, ast.Dict):
                raise InputError(f"{source}: {symbol} has no literal attrs dictionary")
            schema = {}
            for key, attr in zip(attrs.keys, attrs.values):
                if key is None or not isinstance(attr, ast.Call) or not isinstance(attr.func, ast.Attribute) or getattr(attr.func.value, "id", None) != "attr":
                    raise InputError(f"{source}: cannot read a repository attribute")
                kind = attr.func.attr
                if "label" not in kind:
                    continue
                if kind not in {"label", "label_list", "label_keyed_string_dict"}:
                    raise InputError(f"{source}: unsupported label attribute {kind}")
                default = next((keyword.value for keyword in attr.keywords if keyword.arg == "default"), None)
                schema[literal(key, definitions)] = (kind, literal(default, definitions) if default else None)
            schemas[source, symbol] = (schema, path.parent.as_posix())
        schema, package = schemas[source, symbol]
        supplied = {keyword.arg: keyword.value for keyword in call.keywords}
        if None in supplied or "name" not in supplied:
            raise InputError(f"{call.func.id}: repository arguments must include a literal name")
        name = literal(supplied["name"], module_values)
        if not isinstance(name, str) or name in direct:
            raise InputError(f"invalid or repeated repository name: {name!r}")
        direct[name], dependencies[name] = set(), set()
        # bun_install also reads workspace manifests, patches and file: archives by filesystem path.
        if (source, symbol) == ("//bazel/bun:repositories.bzl", "bun_install"):
            direct[name].add("//:bun_frozen_install_inputs")
        for attr, (kind, default) in schema.items():
            provided = attr in supplied
            value = literal(supplied[attr], module_values) if provided else default
            for item in label_values(kind, value):
                if local := label(item, "" if provided else package):
                    direct[name].add(local)
                elif isinstance(item, str) and item.startswith("@"):
                    dependencies[name].add(item.lstrip("@").split("//", 1)[0])
    if not direct:
        raise InputError("no repository rule invocation was checked")
    resolved = {}

    def resolve(name, active):
        if name in active:
            raise InputError(f"repository input dependency cycle at {name}")
        if name not in resolved:
            inputs = set(direct[name])
            for dependency in dependencies[name]:
                if dependency in direct:
                    inputs.update(resolve(dependency, active | {name}))
            resolved[name] = inputs
        return resolved[name]

    return {name: resolve(name, set()) for name in direct}, len(direct)


def check(root):
    required, count = required_inputs(root)
    tree = ast.parse((root / "bazel/BUILD.bazel").read_text())
    groups = [node.value for node in tree.body if isinstance(node, ast.Expr) and isinstance(node.value, ast.Call)
              and getattr(node.value.func, "id", None) == "repository_inputs"
              and any(keyword.arg == "name" and literal(keyword.value, {}) == "repository_inputs" for keyword in node.value.keywords)]
    if len(groups) != 1:
        raise InputError("bazel/BUILD.bazel must call repository_inputs once")
    data = assignments(ast.parse((root / "bazel/repository_inputs.bzl").read_text()))
    if "REPOSITORY_INPUTS" not in data:
        raise InputError("repository_inputs.bzl declares no REPOSITORY_INPUTS")
    declared = literal(data["REPOSITORY_INPUTS"], {})
    if not isinstance(declared, dict) or set(declared) != set(required):
        raise InputError("repository_inputs.bzl must name exactly the MODULE.bazel repositories")
    for name, expected in required.items():
        if not isinstance(declared[name], list):
            raise InputError(f"{name}: repository inputs must be a label list")
        held = {label(value, "bazel") for value in declared[name]}
        if held != expected:
            raise InputError(f"{name}: repository inputs differ; missing {sorted(expected - held)}, unexpected {sorted(held - expected)}")
    return count, len(set().union(*required.values()))


def main():
    try:
        calls, inputs = check(Path(__file__).resolve().parent.parent)
    except (InputError, OSError, SyntaxError) as error:
        print(f"repository-inputs: {error}", file=sys.stderr)
        return 1
    print(f"repository-inputs: {calls} per-repository input sets; all {inputs} local input labels are held")
    return 0


if __name__ == "__main__":
    sys.exit(main())
