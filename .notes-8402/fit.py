import re,sys
d={}
for l in open(sys.argv[1],errors='replace'):
    m=re.match(r'TIME (.{24}) +(\d+) +\d+ KB read +([\d.]+) go +([-\d.]+) more +[-\d.]+ \| write +([\d.]+) go +([-\d.]+)',l)
    if m: d.setdefault(m[1].strip(),{})[int(m[2])]=[float(x) for x in m.groups()[2:]]
print(f"{'shape':26} read at 1,000: V8 / Go / square part | write at 1,000: V8 / Go / square part")
for k,v in d.items():
    if 1000 in v and 5000 in v:
        r=(v[5000][0]-5*v[1000][0])/20; w=(v[5000][2]-5*v[1000][2])/20
        print(f"{k:26} {v[1000][0]:7.1f} {v[1000][1]:6.1f} {max(r,0):6.1f} | {v[1000][2]:7.1f} {v[1000][3]:6.1f} {max(w,0):6.1f}")
