import json
import sys

population_path, weights_path, groups_text, index_text, partition_path = sys.argv[1:]
groups = int(groups_text)
index = int(index_text)
population = json.load(open(population_path))
rows = json.load(open(weights_path))["rows"]
targets_of = {entry["spec"]: entry["targets"] for entry in population["specs"]}


def spec_seconds(spec, projects):
    name = spec.removeprefix("e2e/")
    total = sum(sum(rows.get(project, {}).get(name, {}).values()) for project in projects)
    return total or 40.0 * max(1, len(projects))


estimates = {}
for target in population["targets"]:
    estimates[target["label"]] = 15.0 + sum(
        spec_seconds(spec, target["projects"]) / max(1, len(targets_of.get(spec, [])))
        for spec in target["specs"]
    )

bins = [{"labels": [], "seconds": 0.0} for _ in range(groups)]
for label in sorted(estimates, key=lambda label: (-estimates[label], label)):
    lightest = min(range(groups), key=lambda number: (bins[number]["seconds"], number))
    bins[lightest]["labels"].append(label)
    bins[lightest]["seconds"] += estimates[label]

json.dump({"groups": bins, "estimates": estimates}, open(partition_path, "w"), indent=2, sort_keys=True)
print("\n".join(sorted(bins[index]["labels"])))
