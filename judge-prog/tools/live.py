import re,shutil,sys
sys.path.insert(0,'/legion/scratch/tmp/impl/judge-prog/tools')
D='packages/envoy/cmd/cipherd/'
src='main/'+D; out='c5/'+D
p='session_paths_live_test.go'; s=open(src+p).read()
def sub(s,a,b):
    assert s.count(a)==1,(a,s.count(a)); return s.replace(a,b)
s=sub(s,'''func (p pathSession) signInAt(hub, token string) (*nats.Conn, error) {''','''func (p pathSession) signInAt(hub, token string, options ...nats.Option) (*nats.Conn, error) {''')
s=sub(s,'''	conn, err := nats.Connect(hub, nats.UserJWT(func() (string, error) { return "-", nil }, sign), nats.Token(token),
		nats.Timeout(10*time.Second), nats.NoReconnect())
	if err == nil {
		p.presents(conn, func() (string, error) { return p.contextOf(token) })''','''	conn, err := nats.Connect(hub, append(options, nats.UserJWT(func() (string, error) { return "-", nil }, sign), nats.Token(token),
		nats.Timeout(10*time.Second), nats.NoReconnect())...)
	if err == nil {
		p.presents(conn, func() (string, error) { return p.contextOf(token) })''')
open(out+p,'w').write(s)
s=open(src+'BUILD.bazel').read()
s=sub(s,'''_FROZEN_SERVER_LIVE_TESTS = [''','''_ENVOY_LOGIN_LIVE_TESTS = [
    "TestADifferenceIsFound",
    "TestAJudgeStoresNothing",
    "TestTheJudgeDecidesAsCipherDoes",
]

_ENVOY_LOGIN_PACE_TESTS = [
    "TestAFrozenJudgeHoldsUpNobody",
    "TestAJudgeWithoutItsDatabaseHoldsUpNobody",
    "TestARunningJudgeHoldsUpNobody",
]

_FROZEN_SERVER_LIVE_TESTS = [''')
s=sub(s,' + _ENDED_RIGHTS_LIVE_TESTS + _FROZEN_SERVER',' + _ENDED_RIGHTS_LIVE_TESTS + _ENVOY_LOGIN_LIVE_TESTS + _ENVOY_LOGIN_PACE_TESTS + _FROZEN_SERVER')
s=sub(s,'''        "command": "cipherd-test-native",
    },
    _HUBPROCESS_BINARIES,
]''','''        "command": "cipherd-test-native",
    },
    {
        "binaries": [{
            "flags": [],
            "path": "$(rlocationpath //packages/envoy/cmd/envoy-login)",
        }],
        "command": "envoy-login",
    },
    _HUBPROCESS_BINARIES,
]''')
s=sub(s,'''        "//packages/envoy/cmd/cipher:cipher_test_time_unit",  # keep
        "//packages/envoy/infra/core:testdata''','''        "//packages/envoy/cmd/cipher:cipher_test_time_unit",  # keep
        "//packages/envoy/cmd/envoy-login",  # keep
        "//packages/envoy/infra/core:testdata''')
i=s.index('    name = "cipherd_test",'); j=s.index('    ],',i); b=s[i:j]
files=re.findall(r'        "([^"]+_test\.go)",\n',b); assert files==sorted(files)
new=sorted(files+['envoy_login_live_test.go']); k=new.index('envoy_login_live_test.go'); a='        "%s",\n'%new[k-1]
s=s[:i]+sub(b,a,a+'        "envoy_login_live_test.go",\n')+s[j:]
s=sub(s,'''# keep
go_test_part(
    name = "cipherd_nats_sets_test",''','''# keep
go_test_part(
    name = "cipherd_envoy_login_test",
    size = "small",
    of = "cipherd_test",
    args = [
        "-test.run",
        anchored(_ENVOY_LOGIN_LIVE_TESTS),
    ],
    check = "//packages/envoy/scripts:database_skips_check",
    deadline = 60,
    services = ["postgres"],
    shared = True,
)

# keep
[
    go_test_part(
        name = name,
        size = "small",
        of = "cipherd_test",
        args = [
            "-test.run",
            anchored([case]),
        ],
        check = "//packages/envoy/scripts:database_skips_check",
        deadline = 60,
        services = ["postgres"],
        shared = True,
    )
    for name, case in zip(
        [
            "cipherd_envoy_login_pace_frozen_test",
            "cipherd_envoy_login_pace_no_database_test",
            "cipherd_envoy_login_pace_test",
        ],
        _ENVOY_LOGIN_PACE_TESTS,
    )
]

# keep
go_test_part(
    name = "cipherd_nats_sets_test",''')
open(out+'BUILD.bazel','w').write(s)
