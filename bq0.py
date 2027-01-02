import os, subprocess
S = os.environ['TMPDIR'] + '/st/'
subprocess.run(['python3', S + 'bq.py', '7368aa9079ca6d8c25b3bfad316fbf9b7a88add4', 'R', 'A'], check=True)
s = open(S + 'bodyq.now.md').read()
a = s.index('Run `R` at'); b = s.index('Checks: ')
s = s[:a] + '''The run at `7368aa9079ca6d8c25b3bfad316fbf9b7a88add4` has started; its results follow here.

Run `20270102T115631Z-8da8e76e1999-2453`, at the commit before it, `8da8e76e1999b6f468c9b6a89fd47b1f616fa08d`, which did not count a backslash before a line end yet: the new tests fail with the condition taken out and pass with it, but for `TestFindQuoteMissWithBackslashesRanksBlocksByTheTextItReads`, which passed both times and has another example now. `go vet` is clean and all tests of `pmdoc` pass. The tests of `docs` and of the API still run there.

''' + s[b:]
open(S + 'bodyq.now.md', 'w').write(s)
