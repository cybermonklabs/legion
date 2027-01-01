"""marks.py <rows> <out dir> <file>: prints the time marks and the sizes that an earlier trial's SQL printed in this Job"""
import os, re, sys
f = os.path.join(os.path.dirname(sys.argv[2].rstrip('/')), sys.argv[3])
if not os.path.exists(f): print('NO MARKS: the earlier output is not here')
else:
    for l in open(f):
        if re.search(r'^\s*AT |PLACES of|TODAY|more than one piece|CAN BE OWED|^SELECT \d', l): print(' '.join(l.split())[:300])
