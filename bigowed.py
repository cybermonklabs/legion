"""bigowed.py <.owed of the small database> <out> <times>: what its searches are owed, as many times over, so that each text of a fill of the full size carries as many words as there."""
import json, sys
k = int(sys.argv[3]); owed = json.load(open(sys.argv[1]))
for o in owed.values():
    o['reached'] *= k; o['whole'] *= k; o['papers'] = {a: n * k for a, n in o['papers'].items()}; o['lists'] = {x: [a * k, b * k] for x, (a, b) in o['lists'].items()}
json.dump(owed, open(sys.argv[2], 'w')); print('BIGSOURCE owed to the padding:', sum(max(0, a - b) for o in owed.values() for a, b in o['lists'].values()), 'places; to the documents:', sum(sum(o['papers'].values()) for o in owed.values()))
