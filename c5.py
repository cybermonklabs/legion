from carry import *
A, V, P = D + 'docs/api.go', D + 'docs/service.go', D + 'api/documents/deps_documents.go'
R1, R2 = D + 'api/apitest/testserver/testserver_documents.go', D + 'api/apitest/testserver/server.go'
def deps(at):
    s = show(at, P).decode()
    s = sub(s.encode(), [
     ('	SpecForm *core.SpecForm\n	Text     doctext.Codec\n}', '	SpecForm *core.SpecForm\n}'),
     ('	codec := input.Text\n	if codec == nil {\n		codec = documents.Codec()\n	}\n', ''),
    ]).decode()
    a = s.index('// NewDocumentsDeps '); b = s.index('func NewDocumentsDeps(')
    s = s[:a] + '// NewDocumentsDeps gives the API the code that the document service reads and writes with, and the one\n// memory of the texts that it has read.\n' + s[b:]
    assert s.count('Text: codec, Texts: doctext.NewTexts(codec)') == 1, s[b:]
    s = s.replace('Text: codec, Texts: doctext.NewTexts(codec)', 'Text: documents.Codec(), Texts: documents.Texts()').replace('doctext.NewDisplay(codec, ', 'doctext.NewDisplay(documents.Codec(), ')
    if 'doctext.' not in s: s = s.replace('	"github.com/sjawhar/envoy/internal/dispatch/doctext"\n', '')
    return subprocess.run(['gofmt'], input=s.encode(), capture_output=True, check=True).stdout
def checks(at):
    files = {P: deps(at),
     A: sub(show(at, A), [('	Codec() doctext.Codec\n', '	Codec() doctext.Codec\n	Texts() *doctext.Texts\n')]),
     V: sub(show(at, V), [('func (s *Service) Codec() doctext.Codec { return s.codec }\n', 'func (s *Service) Codec() doctext.Codec { return s.codec }\n\n// Texts reads comments, questions and messages with that code. The process has this one, so what a\n// write read before its transaction is known inside it.\nfunc (s *Service) Texts() *doctext.Texts { return s.texts }\n')]),
     R1: sub(show(at, R1), [('documentService), Text: options.Text}', 'documentService)}')]),
     R2: sub(show(at, R2), [('		Metrics: options.Metrics,\n	}))\n	if leaveOwed {', '		Metrics: options.Metrics, Text: options.Text,\n	}))\n	if leaveOwed {')])}
    b = D + 'api/documents/BUILD.bazel'
    if b'doctext"' not in files[P]:
        files[b] = sub(show(at, b), [('        "//packages/envoy/internal/dispatch/doctext",\n', '')])
    return files
def dx(at):
    b = D + 'api/documents/BUILD.bazel'
    return show(at, b)
carry({'checks': (checks, 'dispatch: the API and the documents share the memory of read texts\n\nEach had one of its own. So what the API read before its transaction\nwas unknown to the ledger of the documents inside it, and a question\nwould have asked the editor\'s code there.')},
 resolve={'excerpts': {P: deps, D + 'api/documents/BUILD.bazel': dx}})
