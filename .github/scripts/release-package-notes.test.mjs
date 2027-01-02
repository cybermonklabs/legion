import assert from 'node:assert/strict';
import {cpSync, existsSync, mkdirSync, mkdtempSync, readFileSync, writeFileSync} from 'node:fs';
import {join} from 'node:path';
const root=import.meta.dir;
const source=join(root,'../..');
const {Lexer,Parser,Evaluator,data}=await import(process.env.LEGION_ACTIONS_EXPRESSIONS);
let cancelled=false;
const statuses=['always','cancelled'].map(name=>({name,minArgs:0,maxArgs:0,call:()=>new data.BooleanData(name==='always'||cancelled)}));
const functions=new Map(statuses.map(status=>[status.name,status]));
function evaluate(expression,context) {
  const text=expression.trim().replace(/^\$\{\{/,'').replace(/\}\}$/,'');
  const ast=new Parser(new Lexer(text).lex().tokens,Object.keys(context),statuses).parse();
  return new Evaluator(ast,JSON.parse(JSON.stringify(context),data.reviver),functions).evaluate().coerceString();
}
const project=(obj,context)=>Object.fromEntries(Object.entries(obj??{}).map(([k,v])=>[k,v.replace(/\$\{\{[\s\S]+?\}\}/g,x=>evaluate(x,context))]));
const load=name=>Bun.YAML.parse(readFileSync(join(source,'.github/workflows',name),'utf8'));
const jobs=load('worker-image.yaml').jobs;
const planner=load('dispatch-grant-backfill.yaml');
const planned=planner.jobs.plan_releases;
const publisher=jobs.publish;
const publisherStep=id=>publisher.steps.find(s=>s.id===id);
const work=mkdtempSync(join(process.env.TMPDIR,'notes-qualification.'));
console.log(work);
const clean=Buffer.from('# A checked release note\n');
const canary='fixture-disclosure-canary';
const wrong=Buffer.from(`# ${canary}\n`);
const hash=bytes=>Bun.CryptoHasher.hash('sha256',bytes,'hex');
const provenance={outcome:'success',outputs:{}};
const families=[['pi_envoy','pi-envoy','pi_envoy','pi_envoy_notes_origin','Publish Pi Envoy'],
  ['pi_legion','pi-legion','pi_legion','pi_legion_notes_origin','Publish Pi Legion'],
  ['pi_dispatch','pi-dispatch','pi_dispatch','pi_dispatch_origins','Publish Pi Dispatch'],
  ['claude_envoy','claude-envoy','claude','claude_notes_origin','Publish the Claude Envoy release'],
  ['codex_envoy','codex-envoy','codex','codex_notes_origin','Publish Codex Envoy'],
  ['pi_cipher','pi-cipher','pi_cipher','pi_cipher_notes_origin','Publish Pi Cipher'],
  ['claude_code_cipher','claude-code-cipher','claude_code_cipher','claude_code_cipher_notes_origin','Publish Claude Code Cipher'],
  ['codex_cipher','codex-cipher','codex_cipher','codex_cipher_notes_origin','Publish Codex Cipher'],
  ['claude_code_dispatch','claude-code-dispatch','claude_code_dispatch','claude_code_dispatch_notes_origin','Publish Claude Code Dispatch'],
  ['codex_dispatch','codex-dispatch','codex_dispatch','codex_dispatch_notes_origin','Publish Codex Dispatch']];
const marks=families.map(([, ,id])=>id);
function fixture([family,packageName,id,origin,release],scenario) {
  const job=jobs[id==='pi_dispatch'?'publish_dispatch':id==='claude'?'publish_claude':'publish'];
  const step=id=>job.steps.find(s=>s.id===id);
  const byName=name=>job.steps.find(s=>s.name===name);
  const dir=join(work,`${packageName}.${scenario}`);
  const workspace=join(dir,'workspace');
  const scriptDir=join(workspace,'.github/scripts');
  mkdirSync(scriptDir,{recursive:true});
  for(const name of ['release-package-notes.sh'])
    cpSync(join(source,'.github/scripts',name),join(scriptDir,name));
  writeFileSync(join(scriptDir,'release-publish-npm.sh'),`#!/bin/bash\nset -eu\nprintf 'npm %s\\n' "$1" >> "$EFFECTS"\n[[ $FAIL_NPM != 1 ]]\n`,{mode:0o700});
  writeFileSync(join(scriptDir,'release-npm-package-exists.sh'),"#!/bin/bash\nprintf '%s\\n' \"$DISPATCH_EXISTS\"\n",{mode:0o700});
  writeFileSync(join(scriptDir,'release-create.sh'),`#!/bin/bash\nset -eu\nprintf 'release %s\\n' "$1" >> "$EFFECTS"\ncat "$2" >> "$EFFECTS"\n`,{mode:0o700});
  const output=join(dir,'out');
  const effects=join(dir,'effects');
  writeFileSync(effects,'');
  const pkg=Buffer.from('fixture checked package\n');
  {
    const name=packageName;
    const pkgDir=join(dir,'packages',`${name}-tarball`);
    mkdirSync(pkgDir,{recursive:true});
    writeFileSync(join(pkgDir,`sjawhar-${name}-1.2.3.tgz`),pkg);
  }
  const actualPlan=Object.fromEntries(families.map(([name])=>[name,{notes:'false',version:'1.2.3',state:'skipped'}]));
  actualPlan[family]={notes:scenario==='no-notes'?'false':'true',version:'1.2.3',state:'reserved'};
  actualPlan.legion={notes:'false',state:'reserved',version:'5.0.0',previous:'4.9.0'};
  actualPlan.legion_embed_ready=true;
  const plannedBytes=scenario==='invalid-utf8'?Buffer.from([0xff]):scenario==='not-text'?Buffer.from([0x41,0,0x0a]):clean;
  const artifactId='31';
  const notes=join(dir,'notes',`${packageName}-notes`,'release-notes.md');
  const prior={artifact_attempt:scenario==='future-attempt'?'3':'1',plan:JSON.stringify(actualPlan)};
  if(scenario!=='no-notes') {
    prior[`${family}_notes_id`]=scenario==='missing-id'?'':artifactId;
    prior[`${family}_notes_digest`]=hash(plannedBytes);
  }
  const builds={plan_and_reserve:{outputs:prior},pi_dispatch_build:{result:'success',outputs:{artifact_id:'37',payload_digest:hash(pkg)}},
    worker_image:{result:'success',outputs:{artifact_id:'38'}},legion_build:{result:'success',outputs:{}},
    daemon_rollback:{result:'success',outputs:{}}};
  const context={github:{token:'fixture'},runner:{temp:dir},secrets:{},
    needs:{freshness:{result:'success',outputs:{tip:'a'.repeat(40),worker_release_key:'a'.repeat(40)}}},
    inputs:{builds:JSON.stringify(builds)},steps:{validated:provenance,npm:provenance,
      source:{outcome:'success',outputs:{current:'true',...Object.fromEntries(marks.flatMap(name=>[[name,'true'],[`${name}_tag_object`,'a'.repeat(40)]]))}}}};
  for(const key of marks) context.steps[`${key}_package`]=provenance;
  context.env=project(job.env,context);
  const env={PATH:process.env.PATH,GITHUB_WORKSPACE:workspace,RUNNER_TEMP:dir,GITHUB_OUTPUT:output,
    DISPATCH_EXISTS:scenario==='first-version'?'false':'true',
    GITHUB_EVENT_NAME:'push',GITHUB_RUN_ATTEMPT:'2',EFFECTS:effects,FAIL_NPM:scenario==='npm-fails'?'1':'0',...context.env};
  function shell(current) {
    return Bun.spawnSync(['bash','-eo','pipefail','-c',current.run],{cwd:dir,env:{...env,...project(current.env,context)},stdout:'pipe',stderr:'pipe'});
  }
  function run(current,key=current?.id) {
    assert.ok(current,key);
    if(current.if&&evaluate(current.if,context)!=='true') {
      if(key) context.steps[key]={outcome:'skipped',outputs:{}};
      return 'skipped';
    }
    writeFileSync(output,'');
    if(current.uses) {
      assert.match(current.uses,/^actions\/download-artifact@[a-f0-9]{40}/);
      const request=project(current.with,context);
      assert.equal(request['digest-mismatch'],'error');
      const name=`${packageName}-notes-1`;
      const catalogue=[{id:'97',name,bytes:wrong},{id:artifactId,name,bytes:plannedBytes}];
      const selected=catalogue.find(artifact=>artifact.id===request['artifact-ids']);
      assert.equal(selected?.id,artifactId);
      assert.equal(request.path,notes.slice(0,notes.lastIndexOf('/')));
      assert.equal(request.name,undefined);
      mkdirSync(request.path,{recursive:true});
      writeFileSync(notes,scenario==='changed-download'?wrong:selected.bytes);
      if(scenario==='extra-member') writeFileSync(join(request.path,'unexpected'),clean);
      if(key) context.steps[key]=provenance;
      return 'success';
    }
    const result=shell(current);
    const outcome=result.exitCode===0?'success':'failure';
    if(key) context.steps[key]={outcome,outputs:Object.fromEntries(readFileSync(output,'utf8').trim().split('\n')
      .filter(Boolean).map(line=>line.split('=')))};
    if(outcome==='failure') writeFileSync(join(dir,`${key??'writer'}.err`),result.stderr);
    return outcome;
  }
  cancelled=scenario==='cancelled';
  run(step(origin));
  run(step(`download_${id}_notes`));
  if(id==='pi_dispatch') run(step('verified_pi_dispatch'));
  run(step(`${id}_notes`));
  if(scenario==='changed-after-check') writeFileSync(notes,wrong);
  if(id==='claude') {
    run(step('claude'));
    run(byName(release));
  } else run(step(id));
  const actual=readFileSync(effects,'utf8');
  const positive=['duplicate-name-exact-id','no-notes'].includes(scenario);
  if(id==='pi_dispatch') {
    if(scenario==='first-version') assert.equal(context.steps.pi_dispatch.outcome,'success');
    const published=project(job.outputs,context).published;
    assert.equal(published,String(positive),scenario);
    const needs={...context.needs,publish_dispatch:{result:'success',outputs:{published}}};
    const acceptance={...context,needs,env:project(publisher.env,context)};
    const ready=evaluate(publisherStep('worker_ready').if,acceptance);
    assert.equal(ready,String(positive),scenario);
    const proof=needs.freshness.outputs;
    const worker_ready={outputs:ready==='true'?{ready,tip:proof.tip,release_key:proof.worker_release_key}:{}};
    const outputs=project(publisher.outputs,{steps:{worker_ready}});
    assert.equal(outputs.worker_tip,positive?proof.tip:'');
    assert.equal(outputs.worker_release_key,positive?proof.worker_release_key:'');
    for(const result of ['success','failure']) {
      assert.equal(evaluate(jobs.publish_worker.if,{needs:{publish:{result,outputs}}}),String(positive),scenario);
    }
  }
  if(positive) {
    const prefixes=`npm @sjawhar/${packageName}\n`;
    assert.equal(actual,`${prefixes}release ${packageName}-v1.2.3\n${scenario==='no-notes'?'':clean}`);
  } else if(scenario==='npm-fails') {
    assert.ok(actual.startsWith('npm ')&&!actual.includes('release '));
  } else assert.equal(actual,'');
  assert.ok(!actual.includes(canary));
  console.log(JSON.stringify({family,scenario,outcome:context.steps[id]?.outcome,writes:actual.split('\n').filter(line=>/^(npm|release) /.test(line)).length}));
  return context;
}
for(const family of families) for(const scenario of ['duplicate-name-exact-id','no-notes','changed-download','changed-after-check',
    'missing-id','future-attempt','invalid-utf8','extra-member','not-text','cancelled']) fixture(family,scenario);
fixture(families[2],'first-version');
const context=fixture(families[2],'npm-fails');
context.env=project(publisher.env,context);
cancelled=false;
for(const id of ['pi_envoy','pi_legion','claude','codex']) context.steps[id]=provenance;
for(const key of ['PI_ENVOY_STATE','PI_LEGION_STATE','CLAUDE_STATE']) context.env[key]='skipped';
assert.equal(context.steps.pi_dispatch.outcome,'failure');
context.needs.publish_dispatch={result:'failure',outputs:{published:'true'}};
assert.equal(evaluate(publisherStep('worker_ready').if,context),'false');
context.needs.publish_dispatch={result:'success',outputs:{published:'false'}};
assert.equal(evaluate(publisherStep('worker_ready').if,context),'false');
context.needs.publish_dispatch.outputs.published='true';
assert.equal(evaluate(publisherStep('worker_ready').if,context),'true');
const workerContext={needs:{publish:{result:'failure',outputs:{worker:'true'}}}};
assert.equal(evaluate(jobs.publish_worker.if,workerContext),'true');
const builds=JSON.parse(context.inputs.builds);
builds.daemon_rollback.result='failure';
const failedRollback={builds:JSON.stringify(builds)};
assert.equal(evaluate(publisherStep('worker_ready').if,{...context,inputs:failedRollback}),'false');
assert.equal(evaluate(jobs.publish_worker.if,{needs:{publish:{result:'failure',outputs:{}}}}),'false');
context.env.CLAUDE_STATE='reserved';
context.needs.publish_claude={result:'failure',outputs:{published:'true'}};
assert.equal(evaluate(publisherStep('worker_ready').if,context),'false');
context.needs.publish_claude.result='success';
assert.equal(evaluate(publisherStep('worker_ready').if,context),'true');
context.env.PI_LEGION_STATE='reserved';
context.steps.pi_legion={outcome:'failure'};
assert.equal(evaluate(publisherStep('worker_ready').if,context),'false');
cancelled=true;
assert.equal(evaluate(jobs.publish_worker.if,workerContext),'false');
cancelled=false;
for(const [family] of families) {
  const artifact=planned.steps.find(s=>s.id===`upload_${family}_notes`);
  assert.ok(artifact?.with?.name.endsWith('-${{ github.run_attempt }}'));
  assert.equal(planned.outputs[`${family}_notes_id`],`\${{ steps.upload_${family}_notes.outputs.artifact-id }}`);
  assert.equal(planner.on.workflow_call.outputs[`${family}_notes_id`].value,`\${{ jobs.plan_releases.outputs.${family}_notes_id }}`);
}
console.log('PASS: exact note IDs and local bytes; worker requires successful embedded packages and respects cancellation');
