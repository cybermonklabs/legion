"""compare.py <log of the head> <log of the base>: exit 0 only if every form of search with the setting off sent the same statements and arguments on both sides."""
import collections, json, os, sys
C = collections.Counter; bad = []
def load(path):
    got, status, order, texts = collections.defaultdict(list), {}, [], {}
    for line in open(path, errors='replace'):
        if line.startswith('ZT|'):
            _, h, s = line.rstrip('\n').split('|', 2); texts[h] = s
        if not line.startswith('ZZ|'): continue
        _, process, repeat, form, rest = line.rstrip('\n').split('|', 4)
        if form not in order: order.append(form)
        if rest.startswith('STATUS '): status[process, repeat, form] = rest
        else: got[process, repeat, form].append(rest)
    return got, status, order, texts
a, sa, fa, ta = load(sys.argv[1]); b, sb, fb, tb = load(sys.argv[2]); out = os.path.dirname(sys.argv[1])
if not fa or not fb: sys.exit(f"FAIL: nothing recorded (forms at the head {len(fa)}, at the base {len(fb)})")
if fa != fb: bad.append(f"the forms are not the same: only head {set(fa)-set(fb)}, only base {set(fb)-set(fa)}")
if set(sa) != set(sb): bad.append("the repeats are not the same on both sides")
keys = sorted({k[:2] for k in sa} & {k[:2] for k in sb}); text = lambda s: s.split('|', 1)[0]
if len({k[0] for k in keys}) < 2 or len(keys) < 6: bad.append(f"only the repeats {keys}, want 2 processes with 3 each")
off, controls = [f for f in fa if not f.startswith('CONTROL')], [f for f in fa if f.startswith('CONTROL')]
if len(controls) != 2: bad.append(f"{len(controls)} controls, want 2")
apart = lambda x, y: max(sum((x-y).values()), sum((y-x).values()))
for side, got in (('base', b), ('head', a)):
    n = d = 0
    for f in off:
        first = C(got[(*keys[0], f)])
        for k in keys[1:]:
            other = C(got[(*k, f)]); n += sum(other.values()); d += apart(first, other)
            for s in list((first-other) + (other-first))[:3]: print(f"   {side} against itself, {f}, {k}: {s[:10]} {s[65:400]}")
    print(f"{side} AGAINST ITSELF: {n} statements of the later repeats against the first, {d} differ")
    if d: bad.append(f"the {side} differs from itself")
total, shown = C(), False
for f in off:
    n = dt = da = 0
    for k in keys:
        x, y = a[(*k, f)], b[(*k, f)]; n += len(x)
        if not x or not y: bad.append(f"{f}, {k}: {len(x)} statements at the head, {len(y)} at the base")
        for s in (sa.get((*k, f), 'no answer'), sb.get((*k, f), 'no answer')):
            if not s.startswith('STATUS 200'): bad.append(f"{f}, {k}: {s}")
        cx, cy = C(x), C(y); tx, ty = C(map(text, x)), C(map(text, y)); dt += apart(tx, ty); da += apart(cx, cy)
        if cx != cy and not shown:
            shown = True; print(f"FIRST DIFFERENCE: {f}, {k}")
            for side, only, texts in (('head', list(cx-cy), ta), ('base', list(cy-cx), tb)):
                if not only: print(f"  {side}: nothing in its place"); continue
                h = text(only[0]); full = json.loads(texts[h]) if h in texts and texts[h].startswith('"') and '\\x' not in texts[h] else texts.get(h, 'full text not stored')
                open(os.path.join(out, f"first-difference-{side}.sql"), 'w').write(full + "\n\n-- arguments: " + only[0].split('|', 2)[2] + "\n"); print(f"  {side}: {only[0][65:400]}\n{full[:6000]}")
    print(f"{'DIFFERS' if da else 'equal'} | {f} | statements {n}, different text {dt}, different text or arguments {da}")
    total.update(statements=n, text=dt, args=da)
for f in controls:
    X, Y = [set(map(text, a[(*k, f)])) for k in keys], [set(map(text, b[(*k, f)])) for k in keys]
    x, y = len(set.intersection(*X) - set.union(*Y)), len(set.intersection(*Y) - set.union(*X))
    print(f"{f} | texts in every repeat of one side and in none of the other: head {x}, base {y}")
    if not x + y: bad.append(f"the control '{f}' shows no difference")
print(f"TOTAL with the setting off: forms {len(off)}, repeats {len(keys)}, statements {total['statements']}, different text {total['text']}, different text or arguments {total['args']}")
for line in bad: print("FAIL:", line)
sys.exit(1 if bad or total['text'] or total['args'] else 0)
