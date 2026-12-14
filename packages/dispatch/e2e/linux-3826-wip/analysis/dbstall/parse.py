import re, sys, json, glob, datetime

KV = re.compile(r'(\w+)=("(?:[^"\\]|\\.)*"|\S*)')

def ts(s):
    return datetime.datetime.strptime(s.rstrip('Z')[:23], '%Y-%m-%dT%H:%M:%S.%f').replace(tzinfo=datetime.timezone.utc).timestamp() * 1000

def parse(path):
    out = []
    with open(path, errors='replace') as f:
        for i, line in enumerate(f):
            if not line.startswith('time='):
                continue
            d = {}
            for k, v in KV.findall(line):
                if v.startswith('"'):
                    v = v[1:-1]
                d.setdefault(k, v)
            try:
                d['t'] = ts(d['time'])
            except Exception:
                continue
            d['line'] = i + 1
            out.append(d)
    return out

def dur_ms(s):
    m = re.fullmatch(r'([0-9.]+)(ns|µs|us|ms|s|m)', s or '')
    if not m:
        m2 = re.fullmatch(r'(\d+)m([0-9.]+)s', s or '')
        if m2:
            return (int(m2.group(1)) * 60 + float(m2.group(2))) * 1000
        return None
    v, u = float(m.group(1)), m.group(2)
    return v * {'ns': 1e-6, 'µs': 1e-3, 'us': 1e-3, 'ms': 1, 's': 1000, 'm': 60000}[u]

def events(path):
    """Each event: (start, end, label, record)."""
    ev = []
    for d in parse(path):
        msg = d.get('msg', '')
        if msg == 'dispatch: request':
            el = int(d.get('elapsed_ms', 0))
            ev.append(dict(kind='req', start=d['t'] - el, end=d['t'], route=d.get('route'), method=d.get('method'),
                           ua=d.get('user_agent', ''), db_ms=int(d.get('db_ms', 0)), db_calls=int(d.get('db_calls', 0)),
                           db_wait=int(d.get('db_wait_ms', 0)), elapsed=el, status=d.get('status'), line=d['line'],
                           caller_kind=d.get('caller_kind'), path=d.get('path')))
        elif msg == 'dispatch: Legion facts pass':
            took = dur_ms(d.get('took')) or 0
            st = ts(d['started'])
            ev.append(dict(kind='bg', start=st, end=st + took, label='legion-facts', took=took, line=d['line'], events=d.get('events')))
        else:
            took = None
            for k in ('took', 'duration', 'elapsed', 'elapsed_ms'):
                if k in d:
                    took = dur_ms(d[k]) if k != 'elapsed_ms' else float(d[k])
                    if took is None and k == 'elapsed_ms':
                        took = float(d[k])
                    break
            ev.append(dict(kind='log', start=d['t'] - (took or 0), end=d['t'], label=msg + (' ' + d['lease'] if 'lease' in d else '')
                           + (' ' + d['index'] if 'index' in d else ''), took=took, line=d['line'], level=d.get('level'), raw=d))
    return ev
