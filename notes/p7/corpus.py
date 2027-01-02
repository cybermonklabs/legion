"""usage: corpus.py <in.tsv> <out.tsv> <name>...: the recorded statements without each record that names one of the tables"""
import re,sys
src,out,names=sys.argv[1],sys.argv[2],sys.argv[3:]
name=re.compile(r'\b('+'|'.join(map(re.escape,names))+r')\b')
records,held=[],[]
for line in open(src,newline=''):
    held.append(line)
    text=''.join(held)
    if text.startswith('#') or text.count('"')%2==0:
        records.append(text); held=[]
assert not held,'an open quote at the end'
kept=[r for r in records if r.startswith('#') or not name.search(r)]
open(out,'w',newline='').write(''.join(kept))
print(f'{len(records)} records, {len(records)-len(kept)} taken out')
for r in records:
    if not r.startswith('#') and name.search(r): print('  ',' '.join(r.split())[:150])
