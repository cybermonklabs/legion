"""bzfix.py: repairs the BUILD files on each of the six branches, on the branch where the fault begins."""
from carry import *
import bz, re
BASE = '94aab37d26598d662c71c41470e2f9e88e617d95'
def key(l): return l.strip().strip('",').replace(':', '!')
def fix(at):
    found = bz.check(BASE, at); by = {}
    for d, rule, what, label in found: by.setdefault(d, []).append((rule, what, label))
    files = {}
    for d, fs in by.items():
        p = d + '/BUILD.bazel'; s = show(at, p).decode()
        for rule, what, label in fs:
            if what == 'src not listed': print('BY HAND', d, label); continue
            m = re.search(r'^\w+\(\n(?:(?!^\)\n).)*?name = "%s".*?^\)\n' % re.escape(rule), s, re.M | re.S)
            b = m.group(0)
            attr = 'srcs' if what == 'src gone' else 'deps'
            x = re.search(r'^    %s = \[(.*?)\]' % attr, b, re.M | re.S)
            if x is None:
                assert what == 'missing'; n = b[:-2] + f'    deps = ["{label}"],\n)\n'
            else:
                items = re.findall(r'"[^"]+"', x.group(1)); lab = f'"{label}"'
                keep = [l for l in x.group(1).split('\n') if '# keep' in l]
                if what == 'missing':
                    lab_full = lab; items.append(lab_full)
                    ours = sorted([i for i in items if i.startswith('"//')], key=key)
                    rest = [i for i in items if not i.startswith('"//')]
                    k = next((n for n, i in enumerate(items) if i.startswith('"//')), 0)
                    items = [i for i in items[:k] if not i.startswith('"//')] + ours + [i for i in items[k:] if not i.startswith('"//')]
                elif any(label in l for l in keep): continue
                else: items = [i for i in items if i != lab]
                body = '\n' + ''.join(f'        {i},' + ('  # keep' if any(i in l for l in keep) else '') + '\n' for i in items) + '    ' if len(items) > 1 else ''.join(items)
                n = b[:x.start(1)] + body + b[x.end(1):]
            s = s.replace(b, n, 1)
        files[p] = s.encode()
    print('BUILD files', [(d.replace(D, ''), [f'{w} {l}'.replace('//' + D, '') for _, w, l in fs]) for d, fs in by.items()], flush=True)
    return files
import carry as c
def go():
    up = c.heads(); below = None; old = None
    for name in c.ORDER:
        at = merge(up[name], below, f'Merge the branch below into the {name} (INFRA-8402)') if below and below != old else up[name]
        old = up[name]
        files = fix(at)
        if files: at = commit(at, files, 'build: the BUILD files name what the packages import (INFRA-8402)')
        up[name], below = at, at; print(name, at, flush=True)
    open(S + '/up.out', 'w').write(''.join(f'{n} {up[n]}\n' for n in c.ORDER))
go()
