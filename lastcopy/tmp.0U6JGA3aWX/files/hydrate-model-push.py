import subprocess as sp

def git(*args, **kwargs):
    return sp.check_output(['git', *args], **kwargs)

def missing():
    raw=git('rev-list','--objects','--missing=print','HEAD','^refs/remotes/merge-inputs/model-reach')
    lines=raw.splitlines()
    assert len(lines)>100, f'Unexpected history census: {len(lines)} objects'
    return [line[1:] for line in lines if line.startswith(b'?')]

old=missing()
print(f'Found {len(old)} missing reachable objects before hydration.',flush=True)
if old:
    for start in range(0,len(old),1500):
        part=old[start:start+1500]
        git('-c','fetch.negotiationAlgorithm=noop','fetch','--no-tags','--no-write-fetch-head','--stdin','origin',input=b'\n'.join(part)+b'\n')
        print(f'Fetched {start+len(part)}/{len(old)} requested objects.',flush=True)
remaining=missing()
assert not remaining, f'Still missing {len(remaining)} reachable objects: {remaining[:3]}'
print('Full outgoing history has no missing reachable objects.',flush=True)
