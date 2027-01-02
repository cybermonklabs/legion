import os
def red(t,src,*subs):
    for s in ('c6','c5','c4','c3','c2','c1','frame','pt'):
        if os.path.exists(s+'/'+src): break
    d=t+'/'+src; x=open(d if os.path.exists(d) else s+'/'+src).read()
    for a,b in subs: assert x.count(a)==1,(src,a,x.count(a)); x=x.replace(a,b)
    os.makedirs(os.path.dirname(d),exist_ok=True); open(d,'w').write(x)
N='packages/envoy/internal/cipher/'; G='docs/site/src/content/docs/broker/operate.md'
g=open('c4/'+G).read(); rows=[l for l in g.splitlines(True) if l.startswith('| `BROKER_NATS_WAKE_READERS`')]; assert len(rows)==1,rows
red('r1',N+'natscallout/judge.go',('var judges = part{judgeName, nil, ','var judges = part{judgeName, (*nats.Msg).Respond, '),('\t"github.com/sjawhar/envoy/natslevel"\n','\t"github.com/nats-io/nats.go"\n\n\t"github.com/sjawhar/envoy/natslevel"\n'))
red('r1',N+'natslogin/login.go',('pools, prepare = []store.Option{readOnly}, prepareJudge','pools, prepare = nil, prepareJudge'))
red('r1','packages/envoy/internal/envoylogin/looks.go',('			return errBrokerNamesNone\n','			return nil\n'))
red('r1',G,(rows[0],''))
red('r2',N+'natscallout/judge.go',('l.hub.Subscribe(natslevel.JudgeQueue)','l.hub.Subscribe(natslevel.Queue(0))'))
red('r2',N+'natslogin/login.go',('		return natscallout.StartJudge(ctx, settings, deps)\n','		return natscallout.Start(ctx, settings, deps)\n'))
red('r2',G,(rows[0],rows[0]+'| `ENVOY_LOGIN_EXAMPLE` | not set | An example. |\n'))
