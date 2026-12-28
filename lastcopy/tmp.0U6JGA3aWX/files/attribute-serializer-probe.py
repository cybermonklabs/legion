from pathlib import Path
import json, os, re, subprocess, tempfile
root=Path(__file__).parent
review=root/'review-edit.6kWsGU/packages/pi-legion/scripts/skill-scenarios/dispatch-blocks.go'
envoy=root/'packages/envoy'
code=review.read_text()
block=re.search(r'(?ms)^type block struct \{.*?^\}',code)[0]
render=re.search(r'(?ms)^func renderedBlocks\(.*?^\}',code)[0]
probe=r'''
func TestAttributes(t *testing.T) {
    var nilAttrs model.ArtifactBlock
    emptyAttrs := nilAttrs
    entry := reflect.ValueOf(&emptyAttrs).Elem().FieldByName("Attributes")
    entry.Set(reflect.MakeSlice(entry.Type(), 0, 0))
    typed := nilAttrs
    value := reflect.ValueOf(&typed).Elem().FieldByName("Attributes")
    value.Set(reflect.MakeSlice(value.Type(), 1, 1))
    value.Index(0).FieldByName("Name").SetString("size")
    value.Index(0).FieldByName("Value").SetString("90m")
    value.Index(0).FieldByName("Kind").SetString("minutes")
    value.Index(0).FieldByName("Minutes").SetString("90")
    out := renderedBlocks("", []model.ArtifactBlock{nilAttrs, emptyAttrs, typed})
    for i, block := range out {
        data, err := json.Marshal(block)
        if err != nil { t.Fatal(err) }
        var fields map[string]json.RawMessage
        if err := json.Unmarshal(data, &fields); err != nil { t.Fatal(err) }
        if i < 2 && fields["attributes"] != nil { t.Fatalf("case %d emitted %s", i, data) }
        if i == 2 && string(fields["attributes"]) != `[{"name":"size","value":90,"kind":"minutes"}]` { t.Fatalf("typed attribute changed: %s", data) }
    }
}
'''
with tempfile.TemporaryDirectory(dir=root) as tmp:
    tmp=Path(tmp)
    (tmp/'go.mod').write_text('module github.com/sjawhar/envoy/reviewprobe\n\ngo 1.27.3\n')
    work=tmp/'go.work'
    work.write_text(f'go 1.27.3\n\nuse (\n\t{envoy}\n\t{tmp}\n)\n')
    (tmp/'attrs_test.go').write_text('package reviewprobe\n\nimport ("testing";"encoding/json";"reflect";"github.com/sjawhar/envoy/internal/dispatch/model")\n'+block+'\n'+render+'\n'+probe)
    for name, more in [('Pre-move Envoy', []), ('Current Envoy', ['-overlay',str(tmp/'head.json')])]:
        if more:
            mods=json.loads((root/'exact-head-sources.json').read_text())
            selected={str(envoy/key): val for key,val in mods.items() if key in {'internal/dispatch/model/model.go','internal/dispatch/blockwire/blockwire.go'}}
            assert len(selected)==2
            (tmp/'head.json').write_text(json.dumps({'Replace':selected}))
        print(name,flush=True)
        subprocess.run(['go','test','-p','2','-count=1','-v',*more,'.'],cwd=tmp,env={**os.environ,'GOWORK':str(work)},check=True)
