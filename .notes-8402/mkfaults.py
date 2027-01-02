import difflib, os
base=os.path.join(os.path.dirname(os.path.abspath(__file__)),'g')
rel='packages/envoy/internal/dispatch/editorengine/'
faults={
 'answer-not-released':('instance.go',[('	defer answer.Release()\n','')]),
 'one-limit-per-instance':('engine.go',[('	HeapGrowth = 4\n','	HeapGrowth = 1\n')]),
 'passed-memory-limit-not-reported':('instance.go',[('    enter(100);\n','')]),
 'stopped-instance-not-replaced':('engine_v8.go',[('''		defer leave()
		fresh, err := e.newInstance()
		if err != nil {
			e.vacate()
			return
		}
		e.put(fresh)
	})
''','''		defer leave()
		e.vacate()
	})
''')]),
 'large-calls-take-every-instance':('engine_v8.go',[('max(1, config.Instances/2)','config.Instances')]),
 'turbofan-on':('instance.go',[('"--no-turbofan", "--no-maglev-inlining"','"--no-maglev-inlining"')]),
 'maglev-inlining-on':('instance.go',[('"--no-turbofan", "--no-maglev-inlining"','"--no-turbofan"')]),
}
for name,(file,subs) in faults.items():
    old=open(f'{base}/{rel}{file}').read(); new=old
    for a,b in subs:
        assert new.count(a)==1,(name,new.count(a)); new=new.replace(a,b)
    d=difflib.unified_diff(old.splitlines(True),new.splitlines(True),'a/'+rel+file,'b/'+rel+file)
    open(f'{base}/{rel}faults/{name}.patch','w').write(''.join(d))
