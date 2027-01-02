import sys,json,importlib.util
from pathlib import Path
from mutagen.mp3 import MP3
w=Path(sys.argv[1]); sec=json.load(open(sys.argv[2]))
spec=importlib.util.spec_from_file_location("edl",w/"edl.py"); edl=importlib.util.module_from_spec(spec); spec.loader.exec_module(edl)
S={s["file"]:s for s in sec}
def at(f,a):
    s=S[f]; m={"start":0.0,"end":s.get("actSeconds",s["wallSeconds"])-(0.0 if "actSeconds" in s else 0.42),**s["marks"]}
    return m[a.mark]+a.offset
T=0; last=0
for c in edl.CLIPS:
    b,e=at(c.source,c.start),at(c.source,c.end)
    for p,a in c.narration:
        t=T+at(c.source,a)-b; d=MP3(w/"narration"/f"{p}.mp3").info.length
        print(f"{c.id:11}{p:17} {t:6.2f}..{t+d:6.2f} len {d:4.2f} gap {t-last:5.2f}{'  <<<' if t<last or t+d>T+e-b else ''}"); last=t+d
    T+=e-b
print("end",round(T,2),"tail",round(T-last,2))
