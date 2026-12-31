# fit_driver.py FILE: the driver for a part that takes the session's times and leaves the standstill to the holder.
import sys
p=sys.argv[1]; t=open(p).read()
t=t.replace('leaseDefaults()','DefaultTimes()')
i=t.index('	_, since, _ := p.l.stillSince('); j=t.index('\n}\n',i); t=t[:i].rstrip('\n')+'\n}\n'+t[j+3:]
t=t.replace('	told  bool\n','').replace('	still *time.Timer\n','')
open(p,'w').write(t)
