"""endscost.py <side> <the writer's log> <before.txt> <written.txt> <vacuumed.txt>: what the first write of the ends cost, from three readings of ends/first-write.sql. Ends in an error unless every end is written and right."""
import re, sys
def reading(path):
    lines = open(path).read().splitlines(); cells = lambda s: [x.strip() for x in s.split('|')]; i = next(k for k, l in enumerate(lines) if l.strip().startswith('at ') and 'ends_written' in l)
    out = dict(zip(cells(lines[i]), cells(lines[i + 2]))); hi, lo = out['wal'].split('/'); out['wal'] = (int(hi, 16) << 32) + int(lo, 16)
    out['indexes'] = sum(int(m.group(1)) for l in lines if (m := re.match(r'\s*search_text_versions_\w+\s*\|\s*(\d+)\s*$', l))); w = next(k for k, l in enumerate(lines) if l.strip() == 'wrong_ends'); out['wrong'] = int(lines[w + 2]); return out
if sys.argv[2] == 'again':  # endscost.py <side> again <state.txt>: a database kept from an earlier trial still holds every end, and right
    try: now = reading(sys.argv[3])
    except (OSError, StopIteration, KeyError, IndexError, ValueError) as e: sys.exit(f'PROVES NOTHING: the ends could not be read: {type(e).__name__} {e}')
    good = now['ends_written'] == 't' and now['wrong'] == 0 and int(now['ended']) > 0; print(f"ENDS {sys.argv[1]}, kept from an earlier trial: written {now['ends_written']}, {int(now['ended']):,} have ended, {now['wrong']} wrong: {'HOLDS' if good else 'DOES NOT HOLD'}"); sys.exit(not good)
side = sys.argv[1]; log = open(sys.argv[2]).read()
try: before, written, after = map(reading, sys.argv[3:6])
except (OSError, StopIteration, KeyError, IndexError, ValueError) as e: sys.exit(f'PROVES NOTHING: a state of the ends could not be read: {type(e).__name__} {e}')
found = re.search(r'^ENDS batches (\d+), versions (\d+), rows (\d+), ([\d.]+) s, longest batch ([\d.]+) s, (\d+) over 5 s, error <nil>', log, re.M)
if not found: sys.exit('PROVES NOTHING: the writer did not end well')
gb, whole = (lambda b: f'{b / 1e9:.2f} GB'), (lambda x: int(x['heap_and_text_bytes']) + x['indexes']); wal = written['wal'] - before['wal']; seconds = float(found.group(4))
print(f"ENDS COST {side}: {seconds:.0f} s for {int(found.group(2)):,} versions, {int(found.group(3)):,} rows written in {int(found.group(1)):,} batches, the longest {found.group(5)} s; log {gb(wal)}, {wal / seconds / 2**20:.2f} MiB a second")
print(f"ENDS COST {side}: the table without its indexes {gb(int(before['heap_and_text_bytes']))} before, {gb(int(written['heap_and_text_bytes']))} written, {gb(int(after['heap_and_text_bytes']))} vacuumed; its main part {gb(int(before['heap_bytes']))}, {gb(int(written['heap_bytes']))}, {gb(int(after['heap_bytes']))}; its indexes {gb(before['indexes'])}, {gb(written['indexes'])}, {gb(after['indexes'])}; all of it {gb(whole(before))}, {gb(whole(written))}, {gb(whole(after))}")
good = before['ends_written'] == 'f' and before['wrong'] > 0 and all(x['ends_written'] == 't' and x['wrong'] == 0 for x in (written, after)) and int(after['ended']) > 0
print(f"ENDS {side}: written {after['ends_written']}, {int(after['ended']):,} of {int(after['versions']):,} versions have ended, wrong ends {before['wrong']:,} before, {written['wrong']} written, {after['wrong']} vacuumed: {'HOLDS' if good else 'DOES NOT HOLD'}"); sys.exit(not good)
