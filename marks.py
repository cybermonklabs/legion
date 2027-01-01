"""marks.py <rows> <out dir> <file>: prints the time marks of an earlier trial's SQL output in this Job"""
import glob, re, sys
for f in glob.glob('/work/**/try-za-places-make-sql.txt', recursive=True)[:1]:
    for l in open(f):
        if re.search(r'^\s*AT |PLACES of|TODAY|more than one piece|CAN BE OWED|^SELECT \d', l): print(' '.join(l.split())[:300])
