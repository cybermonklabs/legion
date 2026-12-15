#!/usr/bin/env python3
"""Pair CI legs by target and let bazel-cache compare their native test results."""

import argparse
import json
import subprocess
import sys
from collections import defaultdict
from pathlib import Path

UNCACHEABLE = {"external", "no-cache", "no-remote-cache", "no-remote", "local"}


def read_tags(path):
    tags = {}
    with path.open(encoding="utf-8") as stream:
        for line in stream:
            event = json.loads(line)
            target = event.get("id", {}).get("targetConfigured", {})
            configured = event.get("configured")
            if target.get("label") and not target.get("aspect") and isinstance(configured, dict):
                label = target["label"]
                value = configured.get("tag", [])
                if not isinstance(value, list) or any(not isinstance(tag, str) for tag in value):
                    raise ValueError(f"{label}: invalid configured tags in {path}")
                if label in tags and tags[label] != value:
                    raise ValueError(f"{label}: inconsistent configured tags in {path}")
                tags[label] = value
    return tags


def read_sources(path):
    sources = defaultdict(set)
    with path.open(encoding="utf-8") as stream:
        for line in stream:
            event = json.loads(line)
            label = event.get("id", {}).get("testResult", {}).get("label")
            result = event.get("testResult")
            if label and isinstance(result, dict):
                cached = result.get("cachedLocally", False) or (result.get("executionInfo") or {}).get("cachedRemotely", False)
                sources[label].add("cached" if cached else "executed")
    return sources


def index(legs):
    result = {}
    for job, parts in legs.items():
        for leg, entry in parts.items():
            for label in entry["labels"]:
                if label in result:
                    raise ValueError(f"{label}: appears in more than one leg")
                result[label] = (job, leg)
    return result


def pair(fresh, cached, tags):
    fresh_index, cached_index = index(fresh), index(cached)
    pairs = defaultdict(list)
    problems = []
    for label, (job, leg) in sorted(fresh_index.items()):
        if label not in tags:
            problems.append(f"{label}: fresh run has no configured tags")
            continue
        if UNCACHEABLE.intersection(tags[label]):
            continue
        other = cached_index.get(label)
        if other is None:
            problems.append(f"{label}: cached run did not select this target")
        elif other[0] != job:
            problems.append(f"{label}: cached run used {other[0]}, fresh run used {job}")
        else:
            pairs[(job, leg, other[1])].append(label)
    return dict(pairs), problems


def bep(root, job, leg):
    return root / f"bazel-bep-{job}-{leg}" / "ordinary" / "bep.json"


def target_path(label):
    package, name = label.removeprefix("//").split(":", 1)
    return Path(package) / name


def compare(reader, fresh_dir, cached_dir, fresh_selection, cached_selection, output):
    fresh_legs = json.loads(fresh_selection.read_text())["legs"]
    cached_legs = json.loads(cached_selection.read_text())["legs"]
    tags = {}
    problems = []
    for job, parts in fresh_legs.items():
        for leg, entry in parts.items():
            if not entry["labels"]:
                continue
            try:
                tags.update(read_tags(bep(fresh_dir, job, leg)))
            except (OSError, ValueError, json.JSONDecodeError) as error:
                problems.append(f"{job} leg {leg}: fresh evidence cannot be read: {error}")
    pairs, missing = pair(fresh_legs, cached_legs, tags)
    problems.extend(missing)
    fresh_index = index(fresh_legs)
    sources = {}
    for job, parts in cached_legs.items():
        for leg, entry in parts.items():
            if not entry["labels"]:
                continue
            try:
                cached_tags = read_tags(bep(cached_dir, job, leg))
                sources.update(read_sources(bep(cached_dir, job, leg)))
            except (OSError, ValueError, json.JSONDecodeError) as error:
                problems.append(f"{job} leg {leg}: cached evidence cannot be read: {error}")
                continue
            for label in entry["labels"]:
                if label in tags and not UNCACHEABLE.intersection(tags[label]):
                    if label not in cached_tags:
                        problems.append(f"{label}: cached run has no configured tags")
                    elif UNCACHEABLE.intersection(cached_tags[label]):
                        problems.append(f"{label}: cached run marked this target uncacheable")
                if label not in fresh_index:
                    if label not in cached_tags:
                        problems.append(f"{label}: cached run has no configured tags")
                    elif not UNCACHEABLE.intersection(cached_tags[label]):
                        problems.append(f"{label}: fresh run did not select this target")
    count = 0
    for (job, fresh_leg, cached_leg), wanted in sorted(pairs.items()):
        suite = f"{job}-{fresh_leg}-{cached_leg}"
        directory = output / suite
        directory.mkdir(parents=True, exist_ok=True)
        all_labels = fresh_legs[job][fresh_leg]["labels"]
        command = [str(reader), "daily", "--cached-bep", str(bep(cached_dir, job, cached_leg)),
                   "--fresh-bep", str(bep(fresh_dir, job, fresh_leg)), "--suite", suite,
                   "--artifacts", str(directory)]
        for label in all_labels:
            command.extend(["--target", label])
        result = subprocess.run(command, text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, check=False)
        (directory / "comparison.txt").write_text(result.stdout)
        if result.returncode not in (0, 1):
            problems.append(f"{suite}: comparator exited {result.returncode}: {result.stdout}")
            continue
        for label in wanted:
            record = directory / suite / target_path(label) / "comparison.json"
            try:
                row = json.loads(record.read_text())
                if (row["target"] != label or not isinstance(row["match"], bool)
                        or not isinstance(row["problems"], list)
                        or row["match"] != (len(row["problems"]) == 0)):
                    raise ValueError("invalid comparison record")
                count += 1
                if row["match"]:
                    source = "/".join(sorted(sources.get(label, {"unknown"})))
                    print(f"same {label} (group result: {source})")
                else:
                    problems.append(f"{label}: {'; '.join(row['problems'])}")
            except (OSError, ValueError, KeyError, TypeError) as error:
                problems.append(f"{label}: comparison evidence cannot be read: {error}")
    if count == 0:
        problems.append("no cacheable targets were compared")
    for problem in problems:
        message = problem.replace("%", "%25").replace("\r", "%0D").replace("\n", "%0A")
        print(f"::error::{message}", file=sys.stderr)
    print(f"{count} cacheable target(s) compared; {len(problems)} problem(s)")
    return 1 if problems else 0


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("reader", "fresh-dir", "cached-dir", "fresh-selection", "cached-selection", "output"):
        parser.add_argument(f"--{name}", required=True, type=Path)
    args = parser.parse_args()
    try:
        return compare(args.reader, args.fresh_dir, args.cached_dir, args.fresh_selection,
                       args.cached_selection, args.output)
    except (OSError, ValueError, KeyError, TypeError, json.JSONDecodeError) as error:
        print(f"::error::Cannot compare CI results: {error}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
