exec(open('/legion/scratch/tmp/impl/judge-prog/tools/b8b.py').read())
s=sub(s,
('''// startProgram starts envoy-login with the broker's settings and those of its own. Its build looks again every second.
func (s *judgeStand) startProgram(t *testing.T, settings ...string) *brokerProcess {
''','''// envoyLogin runs envoy-login with the broker's settings and those of its own. Its build looks again every second.
func (s *judgeStand) envoyLogin(t *testing.T, settings ...string) *exec.Cmd {
'''),
('''	program := &brokerProcess{Process: cmdtest.Start(t, "envoy-login", command)}
''','''	return command
}

func (s *judgeStand) startProgram(t *testing.T, settings ...string) *brokerProcess {
	t.Helper()
	program := &brokerProcess{Process: cmdtest.Start(t, "envoy-login", s.envoyLogin(t, settings...))}
'''),
)
wr(C+'envoy_login_live_test.go',s)
b=rd(C+'BUILD.bazel')
b=sub(b,
('''_ENVOY_LOGIN_ANSWERS_LIVE_TESTS = [
    "TestTheTestSessionGetsItsToken",
]
''','''_ENVOY_LOGIN_ANSWERS_LIVE_TESTS = [
    "TestACopyThatReachesTwoOfThreeServers",
    "TestAPodEndedWhileBothAnswerStaysOut",
    "TestAWrongCopyNeverJoins",
    "TestBothSetsGoOnWhileOneIsAway",
    "TestTheBrokersNotesSayWhereItStands",
    "TestTheProgramAnswersAsCipherDoes",
    "TestTheProgramCuts",
    "TestTheTestSessionGetsItsToken",
]

_ENVOY_LOGIN_JOIN_TESTS = ["TestTheProgramJoinsAndLeavesUnnoticed"]
'''),
('    "TestTheJudgeDecidesAsCipherDoes",\n','    "TestTheJudgeDecidesAsCipherDoes",\n    "TestTheJudgeSeesBothSets",\n'),
('_ENVOY_LOGIN_PACE_TESTS = [\n','''_ENVOY_LOGIN_OUTAGE_TESTS = [
    "TestACopyComesBackWhileCipherIsAway",
    "TestACopyComesBackWhileCipherIsSlow",
    "TestAFirstCopyNeverJoinsWhileCipherIsAway",
]

_ENVOY_LOGIN_PACE_TESTS = [
'''),
(' + _ENVOY_LOGIN_ANSWERS_LIVE_TESTS + _ENVOY_LOGIN_LIVE_TESTS + _ENVOY_LOGIN_PACE_TESTS + ',' + _ENVOY_LOGIN_ANSWERS_LIVE_TESTS + _ENVOY_LOGIN_JOIN_TESTS + _ENVOY_LOGIN_LIVE_TESTS + _ENVOY_LOGIN_OUTAGE_TESTS + _ENVOY_LOGIN_PACE_TESTS + '),
('''            "flags": [],
            "path": "$(rlocationpath //packages/envoy/cmd/envoy-login)",
''','''            "flags": [
                "-ldflags",
                "-X github.com/sjawhar/envoy/internal/envoylogin.retryBuild=1s",
            ],
            "path": "$(rlocationpath //packages/envoy/cmd/envoy-login:envoy-login_test_retry)",
'''),
('        "envoy_login_answers_live_test.go",\n        "envoy_login_live_test.go",\n','        "envoy_login_answers_live_test.go",\n        "envoy_login_answers_stand_test.go",\n        "envoy_login_join_live_test.go",\n        "envoy_login_live_test.go",\n        "envoy_login_outage_live_test.go",\n'),
('        "//packages/envoy/cmd/envoy-login",  # keep\n','        "//packages/envoy/cmd/envoy-login:envoy-login_test_retry",  # keep\n'),
('''# keep
go_test_part(
    name = "cipherd_envoy_login_test",
''',''.join('''# keep
go_test_part(
    name = "%s",
    size = "small",
    of = "cipherd_test",
    args = [
        "-test.run",
        anchored(%s),
    ],
    check = "//packages/envoy/scripts:database_skips_check",
    deadline = 60,
    services = ["postgres"],
    shared = True,
)

'''%p for p in (('cipherd_envoy_login_join_test','_ENVOY_LOGIN_JOIN_TESTS'),('cipherd_envoy_login_outage_test','_ENVOY_LOGIN_OUTAGE_TESTS')))+'''# keep
go_test_part(
    name = "cipherd_envoy_login_test",
'''),
)
wr(C+'BUILD.bazel',b)
e=rd('packages/envoy/cmd/envoy-login/BUILD.bazel')
e=sub(e,('''go_test(
''','''# keep
go_binary(
    name = "envoy-login_test_retry",
    testonly = True,
    embed = [":envoy-login_lib"],
    visibility = ["//packages/envoy/cmd/cipherd:__pkg__"],
    x_defs = {"github.com/sjawhar/envoy/internal/envoylogin.retryBuild": "1s"},
)

go_test(
'''))
wr('packages/envoy/cmd/envoy-login/BUILD.bazel',e)
