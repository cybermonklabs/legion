N='nred/packages/envoy/internal/cipher/natscallout/'
def edit(p,*pairs):
    s=open(p).read()
    for a,b in pairs: assert s.count(a)==1,(p,s.count(a),a[:100]); s=s.replace(a,b)
    open(p,'w').write(s)
edit(N+'queue.go',('		return s.services\n','		return s.sessions\n'),('> int64(s.settings.maxOpening) {','> int64(maxOpening) {'),('turn.take(ctx, s.opening.slots)','turn.take(context.WithoutCancel(ctx), s.opening.slots)'),
 ('func uncheckedKind(','''func decodeUnchecked(request []byte) (*jwt.AuthorizationRequestClaims, error) {
	var claims jwt.AuthorizationRequestClaims
	payload, err := base64.RawURLEncoding.DecodeString(string(bytes.Split(request, []byte("."))[1]))
	if err != nil {
		return nil, err
	}
	return &claims, json.Unmarshal(payload, &claims)
}

func uncheckedKind('''))
edit(N+'callout.go',('jwt.DecodeAuthorizationRequestClaims(string(msg.Data))','decodeUnchecked(msg.Data)'))
p=N+'queue_test.go'; s=open(p).read()
s+='''
func TestTheOpeningOfABurstIsMeasured(t *testing.T) {
	s := startFlooded(t)
	a := s.service.answer
	_, userKey := testnats.User(t)
	token := strings.Repeat("t", 900)
	const n = 7200
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(2))
	for name, req := range map[string]Request{
		"a session": {Token: token, Sig: "flood", Nonce: "nonce", Host: floodHost},
		"a service": {User: natscred.ServiceUser, Password: token, Nonce: "nonce", Host: floodHost},
	} {
		msg := s.requests.message(t, userKey, signInRow{req: req})
		key := msg.Header.Get(serverXKeyHeader)
		plain, err := a.xkey.Open(msg.Data, key)
		require.NoError(t, err)
		for _, step := range []struct {
			name string
			do   func()
		}{
			{"before, unsealed and checked", func() {
				data, _ := a.xkey.Open(msg.Data, key)
				_, _ = jwt.DecodeAuthorizationRequestClaims(string(data))
			}},
			{"now, unsealed and read", func() { a.open(&nats.Msg{Header: msg.Header, Data: msg.Data}) }},
			{"the check in the room", func() { _, _ = jwt.DecodeAuthorizationRequestClaims(string(plain)) }},
		} {
			work := make(chan struct{}, 2)
			var wait sync.WaitGroup
			began := time.Now()
			for range n {
				wait.Add(1)
				work <- struct{}{}
				go func() {
					defer wait.Done()
					step.do()
					<-work
				}()
			}
			wait.Wait()
			t.Errorf("MEASURED %s, %d bytes sealed, 2 at a time: %s: %d in %s", name, len(msg.Data), step.name, n, time.Since(began).Round(time.Millisecond))
		}
	}
}
'''
for imp in ('strings','runtime','sync'):
    if '\t"%s"\n'%imp not in s: s=s.replace('\t"testing"\n','\t"%s"\n\t"testing"\n'%imp,1)
if 'nats-io/jwt/v2"' not in s: s=s.replace('\t"github.com/nats-io/nats.go"\n','\t"github.com/nats-io/jwt/v2"\n\t"github.com/nats-io/nats.go"\n',1)
open(p,'w').write(s)
