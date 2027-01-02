import shutil,re
shutil.rmtree('/legion/scratch/tmp/impl/login-answer/p9/ured',ignore_errors=True); shutil.copytree('/legion/scratch/tmp/impl/login-answer/p9/u','/legion/scratch/tmp/impl/login-answer/p9/ured')
E='/legion/scratch/tmp/impl/login-answer/p9/ured/packages/envoy/internal/'
def edit(p,*pairs):
    s=open(E+p).read()
    for a,b in pairs: assert s.count(a)==1,(p,s.count(a),a[:90]); s=s.replace(a,b)
    open(E+p,'w').write(s)
edit('envoylogin/path_routes.go',('			told, err := paths.Tell(','			asked.Programs = append([]sessionpath.Path{}, asked.Programs...)\n			told, err := paths.Tell('),
 ('http.MaxBytesReader(w, r.Body, loginwire.MaxBytes)','r.Body'))
edit('cipher/loginwire/loginwire.go',('Actor: l.Actor, Refused: l.Refused, Serves: serves,','Actor: l.Actor, Serves: serves,'),('Projects: l.Projects, Identity: l.Identity}\n}\n\n// List is the list','Projects: l.Projects}\n}\n\n// List is the list'))
edit('cipher/loginclient/loginclient.go',('		request.Header[sendableAgain] = nil\n',''),('\n	sendableAgain = "Idempotency-Key"\n',''),('if again || !errors.Is','if !again || !errors.Is'),
 ('redirects.Refused(client)','client'),('	"github.com/sjawhar/envoy/internal/redirects"\n',''),('err != nil && !c.failing.Swap(true)','err != nil && (c.failing.Swap(true) || true)'))
edit('cipher/loginclient/BUILD.bazel',('        "//packages/envoy/internal/redirects",\n',''))
