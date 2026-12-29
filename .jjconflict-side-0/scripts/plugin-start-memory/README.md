# Plugin start memory

`plugin-start-memory.ts` measures how much anonymous memory the two Oh My Pi plugins, pi-envoy and pi-legion, add to an `omp` process at start.
The work is split into seven subcommands, so that each command starts at most four `omp` processes, one after the other.
`prime`, `pair` and `round` are short; `pack` installs and builds the commit's tree, and can take several minutes.

```text
bun scripts/plugin-start-memory/plugin-start-memory.ts <pack|prime|pair|combine|combine-sets|round|attribute> [options]
```

It needs Linux (`/proc/self/smaps`), Bun and an executable `omp`.
`pack` also needs git, tar, bash, jq and access to the dependency registry or a populated Bun cache.
Set `TMPDIR` to the scratch directory to use.

## Subcommands

`--omp <path>` is an option of `prime`, `pair` and `round`, the subcommands that start `omp`.
It names the `omp` binary, default `/opt/omp/bin/omp.real`, the release binary; `/opt/omp/bin/omp` is a wrapper script and would measure that script's launch too.
It is refused unless it is an executable file.

A plugins directory, the `--plugins <dir>` of `prime`, `pair` and `round`, holds `<dir>/pi-envoy` and `<dir>/pi-legion`: a directory `pack` wrote, or `/opt/legion` in a worker pod.
It is refused when either plugin has no `package.json`, no nonempty `omp.extensions` list, or an extension entry that does not name a file: Oh My Pi can silently skip a missing manifest entry without printing a load error.
It is also refused when it holds a `packed.json` that names no full commit sha.

```text
pack --commit <rev> --out <dir>
```

```text
prime --plugins <dir> --out <cache dir> [--omp <path>]
```

```text
pair --plugins <dir> --order none-first|both-first --out <file.json>
     [--parse-cache <cache dir>] [--plugin-arm both|envoy|legion] [--omp <path>]
```

```text
combine [--bound-mib <n>] <pair1.json> <pair2.json> … <pair13.json> [--out <summary.json>]
```

```text
combine-sets [--bound-mib <n>] <set1.json> <set2.json> <set3.json> <set4.json> <set5.json>
             [--out <summary.json>]
```

```text
round --plugins <dir> --parse-cache <cache dir> --round 1|2|…|13 --out <file.json> [--omp <path>]
```

```text
attribute <round1.json> <round2.json> … <round13.json> --out <summary.json>
```

## Exit status

- 0: the subcommand did its work.

- 2: it refused its subcommand, an option, a value or an input file, before it built or started anything.
  A `--parse-cache` that lacks a file the plugin arm parses, or for `round` a file the `both` arm parses, is refused this way.

- 1: a build step failed, a start measured nothing, or the cache `prime` filled lacks a file.
  `pair` and `round` exit 1 after writing their files with the failure.

- 130 or 143: SIGINT or SIGTERM ended it.
  `pair` and `round` first write their files with the failure when a start was running.

## Worked example: five warm-cache sets

This measurement bounds what the two plugins add to a start at 45 MiB.
It uses five sets of thirteen alternating pairs: 130 measured starts and five separate priming starts.
Run one command at a time, from the repository root, with no other job running during a set.
Pack the plugins once:

```bash
H=scripts/plugin-start-memory/plugin-start-memory.ts
W="$TMPDIR/start-memory-<head sha>"
bun "$H" pack --commit <head sha> --out "$W/plugins"
```

Run the following block for `SET=1`, then repeat it once each for `SET=2`, `SET=3`, `SET=4` and `SET=5`, changing every cache, pair and summary path through `SET`.
Each set starts with its own `prime` command before its thirteen pairs:

```bash
SET=1
bun "$H" prime --plugins "$W/plugins" --out "$W/cache$SET"
bun "$H" pair --plugins "$W/plugins" --parse-cache "$W/cache$SET" --order none-first --out "$W/set$SET-pair1.json"
bun "$H" pair --plugins "$W/plugins" --parse-cache "$W/cache$SET" --order both-first --out "$W/set$SET-pair2.json"
# … one command for each pair up to pair13.json: none-first in odd pairs, both-first in even ones
bun "$H" pair --plugins "$W/plugins" --parse-cache "$W/cache$SET" --order none-first --out "$W/set$SET-pair13.json"
bun "$H" combine "$W"/set"$SET"-pair{1..13}.json --out "$W/set$SET.json"
```

After all five complete summaries exist, aggregate them once:

```bash
bun "$H" combine-sets "$W"/set{1..5}.json --out "$W/five-sets.json"
```

The measurement passes when `combine-sets` prints `bound 45 MiB: pass`.

## Worked example: a four-arm set

Run each command on its own, one after the other, from the repository root, with no other job running while the set runs:

```bash
H=scripts/plugin-start-memory/plugin-start-memory.ts
W="$TMPDIR/start-memory-<head sha>"
bun "$H" pack --commit <head sha> --out "$W/plugins"
bun "$H" prime --plugins "$W/plugins" --out "$W/cache"
bun "$H" round --plugins "$W/plugins" --parse-cache "$W/cache" --round 1 --out "$W/round1.json"
bun "$H" round --plugins "$W/plugins" --parse-cache "$W/cache" --round 2 --out "$W/round2.json"
# … one command for each round up to round13.json, each with its own --round
bun "$H" round --plugins "$W/plugins" --parse-cache "$W/cache" --round 13 --out "$W/round13.json"
bun "$H" attribute "$W"/round{1..13}.json --out "$W/attribution.json"
```
