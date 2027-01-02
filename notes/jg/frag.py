import subprocess
G = '--git-dir=/legion/repos/github.com/cybermonklabs/legion/.git'
D = '/legion/scratch/tmp/fd/jg/'
P = 'packages/envoy/.changes/unreleased/INFRA-10507-unused-tables-Changed-20270101-053100.yaml'
s = subprocess.run(['git', G, 'show', open(D + 'c2').read().strip() + ':' + P], capture_output=True, text=True, check=True).stdout


def put(old, new):
    global s
    assert s.count(old) == 1, old
    s = s.replace(old, new)


put('A server of an earlier release that still runs then can build that index again, and the next start of this version drops it.',
    'A server of an old release, such as legion-envoy-v82.0.0, can build that index again, and the next start of this version drops it. legion-envoy-v102.0.0 and later releases do not build it again.')
put('Do not start the key fill between this deploy and the moment every server runs this version.',
    'Before the deploy, the row of `project_role_holder_marks` in `key_fills` has both `started_at` and `done_at`, or the key fill is paused. Else the fill of an earlier release can be in that step when the table goes, and it stays stopped if its server ends within the next second. `envoy-dispatch key-fill clear-stop` and then `paused = false` in `key_fill_control` let it go on.')
open(D + 'x.frag.yaml', 'w').write(s)
open(D + 'edits3.tsv', 'w').write(P + '\t' + D + 'x.frag.yaml\n')
open(D + 'msg3', 'w').write('''Say in the changelog which release builds the dropped index again, and when to deploy

legion-envoy-v102.0.0 has no code that builds events_repo_project again. The key fill may run during
the deploy, as long as the step of project_role_holder_marks has ended or the fill is paused.

Omp-Session: 01a2cf7b-d505-7337-86ce-ffa575002d03
Legion-Role: implementer
''')
print(s[-1100:])
