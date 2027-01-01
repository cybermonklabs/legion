"""count-cut.py <replay.json> <out dir> db=<database> from=<UTC, YYYY-MM-DD HH:MM> to=<the same>: how many statements of the two forms that words-load4.py compares under writes the server ended for their time, by form. It reads the server's own log, which is kept over restarts, and prints counts alone.
Ends 2 if the log holds no statement that ran out of time, for then it proves nothing."""
import collections, os, re, subprocess, sys
opt = dict(x.split('=', 1) for x in sys.argv[3:]); opt.update({k: opt[k].replace('_', ' ') for k in ('from', 'to')}); dsn = opt.get('dsn') or os.environ['DISPATCH_TEST_DATABASE_URL'].rsplit('/', 1)[0] + '/' + opt['db']
where = subprocess.run(['psql', dsn, '-XAtq', '-c', 'show data_directory'], capture_output=True, text=True, check=True).stdout.strip()
name = opt.get('log') or os.path.join(os.path.dirname(where), 'server.log')
if not os.path.exists(name): print('PROVES NOTHING: the server log is not where it was looked for'); sys.exit(2)
cut, forms, minutes, waits = 0, collections.Counter(), [], False
for l in open(name, errors='replace'):
    if re.match(r'\d{4}-\d\d-\d\d \d\d:\d\d', l):
        inside = opt['from'] <= l[:16] <= opt['to']
        if inside and 'canceling statement due to statement timeout' in l: cut += 1; waits = True; minutes.append(l[11:16]); continue
        if waits and 'STATEMENT:' in l:
            m = re.search(r'STATEMENT:\s+execute (z_d_[A-Z])\(', l); forms[m.group(1) if m else 'another statement'] += 1; waits = False
print(f"STATEMENTS ENDED FOR THEIR TIME between {opt['from']} and {opt['to']}: {cut} | by form:", ', '.join(f'{k} {n}' for k, n in sorted(forms.items())) or 'none with its text', '| at', ' '.join(minutes))
sys.exit(0 if cut and sum(forms.values()) == cut else 2)
