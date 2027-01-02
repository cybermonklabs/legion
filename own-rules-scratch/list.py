exec(open('decide.py').read().split("if __name__=='__main__'")[0])
fs=collections.defaultdict(list)
for n in keep:
    if cls[n][1]!='unaffected': fs[cls[n][0]].append(n)
for f in sorted(fs): print(f,len(fs[f]))
import sys
skip=('alignment_','reading','carry_','manifest_hooks','display_')
L=[n for n in keep if cls[n][1]!='unaffected' and not cls[n][0].startswith(skip)]
L+='parseTrialText parseRealSize parsedPlan checkReanchorReuse scatteredSeed scatteredReplacement typedUploadTree tableOf oddDocuments walkTestTrees parseFixture=recorded parsedDoc=recorded'.split()
open('batch1.txt','w').write('\n'.join(L))
print(len(L))
