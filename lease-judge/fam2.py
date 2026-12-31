import re,subprocess,os,sys
O='/legion/scratch/tmp/t9024/plan360/endings/olds/'; os.chdir(O+'part-a794700e13af/packages/envoy/nativeclient')
G={'fault: B gives it up':'8100708324 9301012046','fault: nobody':'7200138388 7201135756 7400571901 7801544774 9000142017','right: unknown':'7500731757 7600844791 7701335850 7800941749 7900186012 8500589384 8601552407 9501379975 9701325120','right: kept':'7200474233 8301399585 9600117314'}
for b in sys.argv[1:]:
    for g,ns in G.items():
        for n in ns.split():
            c={}
            for i in range(8):
                t=subprocess.run([O+'part-%s.test'%b,'-test.v','-test.run','TestNoOrderOfLate'],env={**os.environ,'OUTCOME':'x','ONE':n},capture_output=True,text=True).stdout
                m=re.search(r'^ENDS (.*)$',t,re.M); k=('found: '+m[1][38:]) if m and m[1] else 'silent' if m else 'NO PLAY'
                c[k]=c.get(k,0)+1
            print(b,'|',g,'|',n,'|',' ; '.join('%dx %s'%(v,k) for k,v in c.items()))
