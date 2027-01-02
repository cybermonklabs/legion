from gitw import *
M = 'bb36a0f776f463f4b42f91d2fb998debc020f46b'
F = 'packages/envoy/internal/dispatch/api/tests/inboxspeed/inbox_speed_test.go'
new = sub(show(M, F), [
 ('type speed struct {\n	guard sync.Mutex\n	calls int', 'type counts struct {\n	calls int'),
 ('	spent time.Duration\n}\n', '	spent time.Duration\n}\n\ntype speed struct {\n	guard sync.Mutex\n	counts\n}\n'),
 ('func (s *speed) take() speed {', 'func (s *speed) take() counts {'),
 ('	taken := speed{calls: s.calls, texts: s.texts, bytes: s.bytes, spent: s.spent}\n	s.calls, s.texts, s.bytes, s.spent = 0, 0, 0, 0\n', '	taken := s.counts\n	s.counts = counts{}\n'),
])
import subprocess
assert subprocess.run(['gofmt', '-l'], input=new, capture_output=True, check=True).stdout.strip() == b''
c = commit(M, {F: new}, 'dispatch: the measurement copies its counts without their lock')
git('push', '-q', 'origin', f'{c}:refs/heads/legion/INFRA-8402.small-texts-measure-2')
open(S + 'ms.head', 'w').write(c); print(c)
