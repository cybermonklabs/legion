"""equal.py <old pairs.json> <new same.jsonl>: the answers of the exact build on a rebuilt database against those on the old one before anything was added to it."""
import json, sys
key = lambda x: (x['at'], x['shape'], x['words'], x['query']); old = {key(x): x['exact'] for x in json.load(open(sys.argv[1]))}; new = {key(x): x['sha']['exact'] for x in map(json.loads, open(sys.argv[2]))}
missing = sorted(set(old) - set(new)); more = sorted(set(new) - set(old)); unlike = sorted(k for k in old if k in new and old[k] != new[k])
print(f"EQUAL: {len(old) - len(missing) - len(unlike)} of {len(old)} answers alike; {len(unlike)} differ {unlike[:3]}; {len(missing)} not asked {missing[:2]}; {len(more)} asked that the old one has not {more[:2]}"); sys.exit(3 if missing or more or unlike or not old else 0)
