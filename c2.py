import re
from carry import *
def references(at):
    files = {}
    for p in sorted({l.split(':')[1] for l in git('grep', '-n', r'NewUnsent(', at, '--', 'packages/envoy').decode().split('\n') if l}):
        s = show(at, p).decode(); out = ''; i = 0
        for m in re.finditer(r'NewUnsent\(', s):
            if s[max(0, m.start()-5):m.start()] == 'func ': continue
            d, j = 1, m.end()
            while d: d += {'(': 1, ')': -1}.get(s[j], 0); j += 1
            tail = re.match(r'\.ReadingWith\(([\w.]+)\)', s[j:])
            arg = tail.group(1) if tail else ('a.Texts' if 'usecases/asking/' in p else 'nil')
            out += s[i:j-1] + ', ' + arg + ')'; i = j + (tail.end() if tail else 0)
        files[p] = (out + s[i:])
    u = D + 'asks/unsent.go'
    s = files[u]
    a = s.index('// ReadingWith is u, whose'); b = s.index('func (u *Unsent) held()'); s = s[:a] + s[b:]
    s = sub(s.encode(), [
     ('// an ask\'s text are read with origins.\nfunc NewUnsent(writes *writequeue.Writes, origins text.Origins) *Unsent {\n	unsent := &Unsent{writes: writes, origins: origins}\n',
      '// an ask\'s text are read with origins, and the text with texts.\nfunc NewUnsent(writes *writequeue.Writes, origins text.Origins, texts *doctext.Texts) *Unsent {\n	unsent := &Unsent{writes: writes, origins: origins, texts: texts}\n')]).decode()
    files[u] = s
    q = D + 'usecases/asking/asks.go'
    for p in list(files):
        files[p] = subprocess.run(['gofmt'], input=files[p].encode(), capture_output=True, check=True).stdout
        if files[p] == show(at, p): del files[p]
    print('references changes', [p.replace(D, '') for p in files])
    return files
carry({'references': (references, 'dispatch: each writer of a question says what reads its text\n\nThe questions of agents were read with the Go code inside the\ntransaction: their writer was made without the codec, which nothing\nrefused. The constructor takes it now.')})
