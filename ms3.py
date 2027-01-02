from gitw import *
M = 'cb728a7bd83e227fdda8b416ab11dd814ee4b405'
F = 'packages/envoy/internal/dispatch/api/tests/inboxspeed/inbox_speed_test.go'
new = sub(show(M, F), [
 ('	"net/http"\n	"slices"\n', '	"net/http"\n	"os"\n	"slices"\n'),
 ('func body(row int', '// TestMain runs the tests with the harness of the API tests.\nfunc TestMain(m *testing.M) { os.Exit(testserver.RunTests(m)) }\n\nfunc body(row int'),
])
import subprocess
assert subprocess.run(['gofmt', '-l'], input=new, capture_output=True, check=True).stdout.strip() == b''
c = commit(M, {F: new}, 'dispatch: the measurement runs in the harness of the API tests')
git('push', '-q', 'origin', f'{c}:refs/heads/legion/INFRA-8402.small-texts-measure-2')
open(S + '/ms.head', 'w').write(c); print(c)
