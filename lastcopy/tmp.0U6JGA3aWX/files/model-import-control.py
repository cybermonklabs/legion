from pathlib import Path
import json, subprocess, tempfile

root=Path.cwd()
source=root/'internal/dispatch/model/model.go'
selection='^(TestCommentDeliveryDoesNotNotifyRoutesForHumanAuthors|TestEveryIssueAttributeReaderPreservesItsReference)$'
packages=['./internal/dispatch/events','./internal/dispatch/pmdoc']
with tempfile.TemporaryDirectory(dir=Path(__file__).parent) as tmp:
    tmp=Path(tmp)
    modified=tmp/'model.go'
    modified.write_bytes(source.read_bytes()+b'\nvar reachReplayNonce string\n\nfunc init() { reachReplayNonce = "infra9347-model-input-control" }\n')
    overlay=tmp/'overlay.json'
    overlay.write_text(json.dumps({'Replace':{str(source):str(modified)}}))
    command=['go','test','-p','2','-run',selection]
    def run(name,extra=()):
        output=subprocess.check_output(command+list(extra)+packages,text=True)
        print(name, output, sep='\n', flush=True)
        lines={line.split()[1].rsplit('/',1)[-1]: '(cached)' in line for line in output.splitlines() if line.split()[:1]==['ok']}
        assert lines.keys()=={'events','pmdoc'}, output
        return lines
    run('warm')
    assert run('unchanged')=={'events': True,'pmdoc': True}
    assert run('one model.go edit', ['-overlay',str(overlay)])=={'events':False,'pmdoc':True}
