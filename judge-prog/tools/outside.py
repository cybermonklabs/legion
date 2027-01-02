import sys; sys.path.insert(0,'/legion/scratch/tmp/impl/judge-prog/tools')
from lib import *
E='packages/envoy/'
edit(E+'docker/Dockerfile',
(' ./cmd/fanout ./cmd/merge-bot-fault-proxy \\\n',' ./cmd/fanout ./cmd/envoy-login ./cmd/merge-bot-fault-proxy \\\n'),
('envoy-catchup, envoy-fanout and envoy-merge-bot-fault-proxy"','envoy-catchup, envoy-fanout, envoy-login and envoy-merge-bot-fault-proxy"'),
('''    go build -ldflags "$build" -o /out/envoy-fanout ./cmd/fanout \\
''','''    go build -ldflags "$build" -o /out/envoy-fanout ./cmd/fanout \\
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) \\
    go build -ldflags "$build" -o /out/envoy-login ./cmd/envoy-login \\
'''),
('COPY --from=build /out/envoy-fanout /usr/local/bin/envoy-fanout\n','COPY --from=build /out/envoy-fanout /usr/local/bin/envoy-fanout\nCOPY --from=build /out/envoy-login /usr/local/bin/envoy-login\n'))
edit(E+'image_targets.bzl',('        "//packages/envoy/cmd/envoy-admin": "envoy-admin",\n        _DISPATCH','        "//packages/envoy/cmd/envoy-admin": "envoy-admin",\n        "//packages/envoy/cmd/envoy-login": "envoy-login",\n        _DISPATCH'))
edit(E+'internal/smoke/BUILD.bazel',('        "envoyinfra_test.go",\n','        "envoy_login_test.go",\n        "envoyinfra_test.go",\n'))
put(E+'internal/smoke/envoy_login_test.go','''//go:build smoke

package smoke

import (
	"strings"
	"testing"
)

func TestEnvoyLoginInImage(t *testing.T) {
	printed := runPackaged(t, "envoy-login", "--help")
	for _, want := range []string{"usage: envoy-login", "envoy-login migrate"} {
		if !strings.Contains(printed, want) {
			t.Fatalf("envoy-login --help printed %q, which lacks %q", printed, want)
		}
	}
}
''')
edit(E+'README.md',('| `envoy-merge-bot-fault-proxy` |','| `envoy-login` | `cmd/envoy-login` ([its guide](cmd/envoy-login/README.md)) | the Envoy image |\n| `envoy-merge-bot-fault-proxy` |'))
s=take(E+'ARCHITECTURE.md'); lines=s.split('\n')
at=next(i for i,l in enumerate(lines) if l.startswith('- What a program needs to decide the hub\'s sign-ins has one place, `internal/cipher/natslogin`'))
end=at+1
while lines[end].startswith('  '): end+=1
lines[end:end]=['- `envoy-login` (`cmd/envoy-login`, `internal/envoylogin`) decides the hub\'s sign-ins in a process of its own, by the code that the broker decides them with.',
'  In this release it is a judge: it sees each question beside the broker, in the hub\'s second queue (`natslevel.JudgeQueue`), logs what it would have answered, and answers nobody.',
'  So the login stands in two programs, and the broker alone answers.',
'  How a `natslogin.Login` is opened says what the program does, and nothing beside it: `Open` is the broker\'s, which makes the login\'s tables, stores and answers. `OpenToAnswer` waits for the tables. `OpenToJudge` waits for them too, over pools that only read, and its service has no function that sends an answer.',
'  A judge asks for a path and a list by `sessionpath.Store.WouldAdmit` and `sessionlist.Store.WouldHold`. Each has the rules of the function that stores, so a new rule belongs where both read it.',
'  Before it joins, the program makes two looks: whether it, its setting and the broker mean one database, and whether the hub\'s file has the keys whose seeds it reads.']
s='\n'.join(lines)
assert s.count('`envoy-read-service.md`, `envoy-fanout.md`, `envoy-intake.md`')==1
s=s.replace('`envoy-read-service.md`, `envoy-fanout.md`, `envoy-intake.md`','`envoy-read-service.md`, `envoy-fanout.md`, `envoy-login.md`, `envoy-intake.md`').replace('describe the listener, the role service, the read service, fan-out, the webhook','describe the listener, the role service, the read service, fan-out, the login of the hub in a program of its own, the webhook')
put(E+'ARCHITECTURE.md',s)
edit('ARCHITECTURE.md',('fan-out `envoy-fanout`, the Dispatch server','fan-out `envoy-fanout`, the login of the hub in a program of its own `envoy-login`, the Dispatch server'))
edit('.dispatch/architecture/envoy.md',('  envoy-listener: build\n','  envoy-listener: build\n  envoy-login: build\n'))
put('.dispatch/architecture/envoy-login.md','''---
title: Envoy login
parent: envoy
depends_on:
  clock: build
  envoy: build
paths: [.dispatch/architecture/envoy-login.md, packages/envoy/cmd/envoy-login, packages/envoy/internal/envoylogin]
---
''')
edit(E+'infra/docs/nats-hub.md',('''   Any client can take such a name, so count only a connection whose `authorized_user` is the public NKey of the auth service.
''','''   Any client can take such a name, so count only a connection whose `authorized_user` is the public NKey of the auth service.
   A connection whose name begins with `envoy-login-judge` has that key too and answers nobody, so do not count it.
'''))
put(E+'cmd/envoy-login/README.md','''# The login of the hub in a program of its own

`envoy-login` decides the sign-ins at the NATS hub outside the secrets broker, by the same code.
This release judges: it listens in the hub's second queue, logs for each sign-in what it would have answered, and answers nobody.
It stores nothing, and it can be stopped at any moment.

The broker's guide says [what a deployment sets before the program starts, what its settings are and how to compare it with the broker](../../../../docs/site/src/content/docs/broker/operate.md#a-judge-beside-the-broker).

## Ports

The program serves three routes at `ENVOY_LOGIN_METRICS_LISTEN_ADDR`, and no others:

| Route | Answer |
| --- | --- |
| `GET /readyz` | 200 while the program is in the second queue of today's servers. Else 503 and one line that says what it waits for. |
| `GET /livez` | 200 while the program works, also while it waits. |
| `GET /metrics` | The broker's series `broker_nats_callout_...` and `broker_nats_path_pool_...`, and `envoy_login_look_failed`. |

## By hand

Without a command the program reads its settings from the environment.
A wrong one ends it with code 1 and one line that names the setting:

```sh
ENVOY_LOGIN_MODE=judge envoy-login
```

`envoy-login migrate` makes the login's tables for a setup without the broker, and `envoy-login --help` describes both.
''')
put(E+'.changes/unreleased/INFRA-9351-login-judge-Added-20270102-120000.yaml','''kind: Added
body: |-
  The new program `envoy-login` decides the sign-ins at the NATS hub outside the broker, and in this
  release it answers nobody. With `ENVOY_LOGIN_MODE=judge` it listens in the hub's second queue
  (`loginJudge`), sees each question beside the auth service, and logs what it would have answered, in
  the same line as the broker. It stores nothing. So a stack can compare the two before the program
  takes over, and can stop it at any moment.

  The broker's guide lists its settings. It reads those that the broker has too by the same names.
  Before it joins, it checks that it has the broker's database for the login (`ENVOY_LOGIN_DATABASE_ID`)
  and the keys in the hub's file (`ENVOY_LOGIN_HUB_KEYS`). `GET /readyz` says what it waits for, and
  `envoy_login_look_failed` shows a check that fails. It counts in the series `broker_nats_callout_...`
  like the broker, with a `login_level` of -1, so select the broker's job in an alert on them.
time: 2027-01-02T12:00:00Z
custom:
  Issue: INFRA-9351
''')
edit('docs/site/BUILD.bazel',('''bun_script_test(
    name = "typecheck",
''','''exports_files(
    ["src/content/docs/broker/operate.md"],
    visibility = ["//packages/envoy/internal/envoylogin:__pkg__"],
)

bun_script_test(
    name = "typecheck",
'''))
