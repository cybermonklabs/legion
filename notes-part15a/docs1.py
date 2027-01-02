import subprocess, os
D='/legion/scratch/tmp/impl/part15a/tree/'
B='a2296efca1f70490c1ffa36e889c01d506bdf415'
def edit(path, pairs):
    t=subprocess.run(['git','-C','/legion/scratch/tmp/impl/w-lossj','show',B+':'+path],check=True,capture_output=True,text=True).stdout
    for a,b in pairs:
        assert t.count(a)==1,(path,t.count(a),a)
        t=t.replace(a,b)
    os.makedirs(os.path.dirname(D+path),exist_ok=True)
    open(D+path,'w').write(t)
edit('packages/envoy/infra/docs/nats-hub.md',[("as in `envoy-broker-callout levels=0-8`, and in its image's label `org.cybermonklabs.envoy.login-levels`.\n",
"as in `envoy-broker-callout keys=AB3DEFGH levels=0-8`, and in its image's label `org.cybermonklabs.envoy.login-levels`.\nThe word `keys=` in the name gives the first eight characters of the public key with which the service signs its answers, the issuer in the hub's `auth_callout`.\n")])
edit('docs/site/src/content/docs/broker/operate.md',[("because the replica already held 1024 requests waiting for a decision, `service_ended`","because the replica already held 1024 requests waiting for a decision, `own_key` for the auth service itself at a server whose file does not name its key, `service_ended`")])
