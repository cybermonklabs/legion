p='/legion/scratch/tmp/fd/zz_floor_drops_proof_test.go'; t=open(p).read()
a='''		testwait.Eventually(t, "the next start of the current build to drop events_repo_project", func() bool { return !index() })
'''
assert t.count(a)==1
t=t.replace(a,'''		for index() && time.Since(began) < 150*time.Second {
			time.Sleep(20 * time.Millisecond)
		}
		for line := range strings.SplitSeq(alone.Output.String(), "\\n") {
			if strings.Contains(line, "retire") {
				t.Logf("the log of that start: %s", line)
			}
		}
		if index() {
			t.Errorf("the next start of the current build left events_repo_project for %s", time.Since(began))
		}
'''); open(p,'w').write(t)
