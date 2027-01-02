# waitlog.py <run id> <job> <out>: waits until the run's log is in the build bucket or its Job is gone, then stores the log
import json,subprocess,sys,time,urllib.error,urllib.parse,urllib.request
run,job,out=sys.argv[1:4]
def token():
    r=urllib.request.Request('http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token',headers={'Metadata-Flavor':'Google'})
    return json.load(urllib.request.urlopen(r,timeout=20))['access_token']
def log():
    u='https://storage.googleapis.com/storage/v1/b/theorem-build-io/o/'+urllib.parse.quote(f'out/legion/{run}/pod.log',safe='')+'?alt=media'
    try:
        with urllib.request.urlopen(urllib.request.Request(u,headers={'Authorization':'Bearer '+token()}),timeout=60) as a, open(out,'wb') as f:
            while (b:=a.read(65536)): f.write(b)
        return True
    except urllib.error.HTTPError as e:
        if e.code==404: return False
        print('bucket read answered',e.code); return False
    except OSError as e:
        print('bucket read failed',e); return False
def jobstate():
    p=subprocess.run(['kubectl','--context','theorem-multikueue','-n','builds','get','job',job,'-o','jsonpath={range .status.conditions[*]}{.type}={.status} {end}'],capture_output=True,text=True,timeout=60)
    return p.stdout.strip() if p.returncode==0 else 'error '+p.stderr.strip()[:160]
i=0
while True:
    if log():
        print('log stored'); break
    if i%8==7:
        try: s=jobstate()
        except subprocess.TimeoutExpired: s='no answer'
        if 'NotFound' in s or 'Complete=True' in s or 'Failed=True' in s:
            time.sleep(20); print('job',s,'log',log()); break
    i+=1; time.sleep(40)
