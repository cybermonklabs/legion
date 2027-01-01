import json,sys,glob,os
for run in sys.argv[1:]:
    for d in sorted(glob.glob(f"/legion/scratch/tmp/tester/cfinal/run-{run}/tester-dies-with-a-message/evidence/*/claude/handled/two-terminals-after-a-lost-server/*")):
        if not os.path.isdir(d): continue
        print("==",run,os.path.basename(d))
        for sub in ("","beside/"):
            for n in ("final-output.jsonl","final-events.jsonl","launch-1/host-stderr.log","launch-1/stdout.log"):
                p=f"{d}/{sub}{n}"
                if not os.path.exists(p): continue
                L=open(p,errors="replace").read().splitlines()
                print("--",sub+n,len(L),"lines")
                for l in L[-12 if n.startswith("final") else -6:]: print("   ",l[:330])
