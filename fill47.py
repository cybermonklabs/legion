import sys
d=sys.argv[1]; head=sys.argv[2]
s=open(d+'/body-tmpl.md').read()
two="- **Two builds** (`dispatch_twobuild_previous_test` and `dispatch_twobuild_previous_documents_test`, run `20270102T014252Z-41610e7bd309-b26b`). The servers of `41610e7bd309` and of `legion-envoy-v102.5.0` run side by side on one database: 105 and 1 cases pass, none is skipped. The older server answers each request, and its writes to the eleven tables hurt nothing. No log names one of the eleven tables as missing (SQLSTATE 42P01). `fd88eea572f2`, an earlier head of this branch, also passes beside `legion-envoy-v93.1.0`. `TestTwoBuildsPassMessagesBothWays` checks too that this build adds nothing to the record."
pk="""- **The Go tests, on the build cluster with Bazel.** At `41610e7bd309`: `store_test` with its shards 61 of 61 (`20270102T014115Z-41610e7bd309-4067`), `workflow_test` 9 of 9 (`…-367a`), `requests_test` 3 of 3 (`…-406e`), the vets of Linux and Darwin (`…-07f2`), and 80 of the 81 targets of `routes` (`…-2801`): `route_tour_test` ran into the 300 seconds of its binary. At `ebd4067d712d`: `legion_test` 6 of 6 (`20270102T013141Z-ebd4067d712d-c62a`). At `02e8ceada253`: 181 of the 182 targets of `cmd/dispatch`, and the last one ran out of time (`20270102T004304Z-02e8ceada253-4aec`).
- **The same packages with plain `go test`.** `store`, `mergebotstore` (124 tests), `workflow` (564), `issues` (574) and `documents` (409) pass, and 1,177 tests of `delivery`, at `ebd4067d712d` (`20270102T010127Z-ebd4067d712d-f779`), and `documents` again at `41610e7bd309`. Four tests fail there, because they need a tool that only Bazel gives them: the two model tests of `outbox` need `quint`, `TestTheCIIntakeWritesALineForEachAnswerToItsDurable` needs DuckDB, and one test of `storetest` needs PostgreSQL 18.7. They fail the same way on `main`."""
s=s.replace('@@TWO@@',two).replace('@@PACKAGES@@',pk)
import re
s,n=re.subn(r'(Checks: `dispatch results --issue INFRA-10519`, at the head `)[0-9a-f]{40}(`\.)',lambda m:m[1]+head+m[2],s); assert n==1
assert '@@' not in s and 'gs://' not in s
open(d+'/body-now.md','w').write(s)
