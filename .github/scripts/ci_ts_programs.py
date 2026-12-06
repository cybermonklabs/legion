"""The TypeScript sources each changes filter must select, derived from its job's existing gate.

Each gate keeps its metadata and supporting constants in a self-contained prefix, before its
other bindings. The shared gate reader evaluates only that prefix, without importing the Go
read discovery of ci_job_reads.py. These aggregates are derived, never a second hand-kept copy.

PROGRAMS entries are (filter, project, why). A project is the directory holding tsconfig.json,
a project file named by the typecheck, or each program a solution references when the step runs
tsc -b: a solution holding only references lists no files, and a composite program lists its own
roots and imported files, not the sources of its references. A job that typechecks several
projects declares one entry per project. The why names the step and the file that holds it.

BUNDLES entries are (filter, entry, why). An entry run with Bun loads a runtime closure that no
tsc program lists. ci_ts_listing.py builds it with bun build --target bun and reads the metafile's
inputs, retaining repository files outside node_modules. A failed build, absent metafile or
metafile with no repository input is refused, never treated as an empty closure.

LISTED entries are (filter, tree, sources, why). The sources tuple names the filters whose
PROGRAMS and BUNDLES supply this filter's files under tree. The changes job writes the union,
sorted, into its listed block. check-ts-filters.sh lists those sources again and refuses a block
that differs, or another pattern that selects files under that tree. A source can be this
filter or another whose compiled or loaded modules the job uses. The why records that relation.

The consumers use all matching tuples and unions or maps of their files. Aggregate gate-discovery
order does not select a source; row order within each gate and every tuple field are retained.
"""

from pathlib import Path

from ci_filter_sources import load_gate_files

PROGRAMS, BUNDLES, LISTED = load_gate_files(
    {}, metadata=("PROGRAMS", "BUNDLES", "LISTED"), root=Path(__file__).resolve().parents[2])
