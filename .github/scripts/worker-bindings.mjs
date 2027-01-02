import assert from 'node:assert/strict';
import { appendFileSync, cpSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from 'node:fs';
import { execFileSync } from 'node:child_process';

const { Lexer, Parser, Evaluator, data } = await import(process.env.LEGION_ACTIONS_EXPRESSIONS);
let cancelled = false;
const statuses = ['always', 'cancelled'].map(name => ({
  name, minArgs: 0, maxArgs: 0, call: () => new data.BooleanData(name === 'always' || cancelled),
}));
const functions = new Map(statuses.map(f => [f.name, f]));

function evaluate(expression, context) {
  const text = expression.trim().replace(/^\$\{\{/, '').replace(/\}\}$/, '');
  const tree = new Parser(new Lexer(text).lex().tokens, Object.keys(context), statuses).parse();
  return new Evaluator(tree, JSON.parse(JSON.stringify(context), data.reviver), functions).evaluate().coerceString();
}

const project = (obj, context) => Object.fromEntries(Object.entries(obj ?? {}).map(([key,value]) =>
  [key,value.replace(/\$\{\{[\s\S]+?\}\}/g, expression => evaluate(expression,context))]));

if (process.argv[2] === '--project-env') {
  const {job, step, context} = JSON.parse(readFileSync(0, 'utf8'));
  const env = project(job, context);
  console.log(JSON.stringify({...env, ...project(step, {...context, env})}));
  process.exit(0);
}

if (process.argv[2] === '--evaluate') {
  const { conditions, context, cancelled: wasCancelled } = JSON.parse(readFileSync(0, 'utf8'));
  cancelled = wasCancelled;
  console.log(JSON.stringify(Object.fromEntries(Object.entries(conditions).map(([key, value]) =>
    [key, evaluate(value, context) === 'true']))));
  process.exit(0);
}

const [, , flows, verifiedImage] = process.argv;
const jobs = Bun.YAML.parse(readFileSync(`${flows}/release.yaml`, 'utf8')).jobs;
const publication = Bun.YAML.parse(readFileSync(`${flows}/worker-image.yaml`, 'utf8')).jobs;
const signer = publication.publish_worker;
const packageSigner = publication.publish;
const step = id => packageSigner.steps.find(s => s.id === id) ?? signer.steps.find(s => s.id === id);

function outputs(file) {
  return Object.fromEntries(readFileSync(file, 'utf8').trim().split('\n').map(line => {
    const i = line.indexOf('=');
    return [line.slice(0, i), line.slice(i + 1)];
  }));
}

function successReceipt(worker_tip, worker_release_key) {
  return {result:'success',outputs:{worker:'true',worker_tip,worker_release_key}};
}
if (process.env.SIGNER_CONTROL) {
  const env = process.env;
  const name = env.SIGNER_CONTROL;
  const context = {
    env, github:{token:'fixture'}, runner:{temp:env.RUNNER_TEMP},
    needs:{publish:successReceipt(env.CHECKED_TIP,env.WORKER_RELEASE_KEY)},
    inputs:{builds:JSON.stringify({plan_and_reserve:{outputs:{plan:env.PLAN}}})},
    steps:{
      source:{outcome:'success',outputs:{current:'true'}}, worker_registry:{outcome:'success'},
      held:{outcome:'success',outputs:{present:'false'}}, worker_layout:{outcome:'success'},
      worker_bundle_names:{outcome:'success',outputs:{digest:env.WORKER_DIGEST}},
    },
  };
  const transition = {
    'late-prerelease':['worker_source','prerelease',0],
    'before-commit':['worker_attest','draft',1],
    'before-archives':['worker','prerelease',2],
    'before-binding':['worker_release_binding','draft',3],
    'before-release':['worker_release_attest','prerelease',4],
    'before-alias':['legion_finish','draft',5],
  }[name];
  for (const op of signer.steps.slice(signer.steps.indexOf(step('worker_source')))
    .filter(s => s.id && !['worker_bundles','worker_bundle_names','unfinished_archives'].includes(s.id))) {
    if (evaluate(op.if,context) !== 'true') continue;
    writeFileSync(env.GITHUB_OUTPUT,'');
    try {
      if (op.uses) {
        assert.match(op.uses,/^actions\/attest-build-provenance@[a-f0-9]{40}$/);
        const subject = project(op.with,context);
        if (op.id === 'worker_attest') {
          assert.deepEqual(subject,{'subject-name':env.WORKER_IMAGE,'subject-digest':env.WORKER_DIGEST});
          appendFileSync(env.CALLS,`attest image ${subject['subject-digest']}\n`);
        } else if (op.id === 'legion_attest') {
          const archives = [...new Bun.Glob(subject['subject-path']).scanSync()].sort();
          assert.deepEqual(archives,['assets/legion-linux-amd64.tar.gz','assets/legion-linux-arm64.tar.gz']);
          const subjects = archives.map(path => `${path}=${Bun.CryptoHasher.hash('sha256',readFileSync(path),'hex')}`);
          appendFileSync(env.CALLS,`attest archives ${subjects.join(' ')}\n`);
        } else if (op.id === 'legion_draft_attest') {
          assert.equal(subject['subject-path'],`${env.RUNNER_TEMP}/worker-draft-receipt.json`);
          assert.equal(readFileSync(subject['subject-path'],'utf8'),'draft_id=441\n');
        } else {
          assert.equal(op.id,'worker_release_attest');
          assert.equal(subject['subject-path'],`${env.RUNNER_TEMP}/worker-release-binding.json`);
          const binding = readFileSync(subject['subject-path']);
          assert.deepEqual(JSON.parse(binding),{
            kind:'legion-worker-release/v1',ref:`refs/tags/legion-v${env.LEGION}`,tag_object:env.GITHUB_SHA,
            source:env.GITHUB_SHA,image:env.WORKER_IMAGE,digest:env.WORKER_DIGEST,
          });
          writeFileSync(`${env.REGISTRY_STATE}/attested-binding.json`,binding);
          appendFileSync(env.CALLS,`attest binding ${env.WORKER_DIGEST}\n`);
        }
      } else {
        execFileSync('bash',['-eo','pipefail','-c',op.run],{env:{...env,...project(op.env,context)},stdio:'pipe'});
      }
      context.steps[op.id]={outcome:'success',outputs:outputs(env.GITHUB_OUTPUT)};
      if (op.id === transition?.[0]) {
        writeFileSync('candidate-release.json',JSON.stringify({
          tag_name:'legion-v1.2.4',draft:transition[1]==='draft',prerelease:transition[1]==='prerelease',
        }));
      }
    } catch (error) {
      if (error.status !== 1) throw error;
      if (name === 'public-retag' && op.id === 'worker_source') {
        assert.match(error.stderr.toString(), /^Reservation legion-v1\.2\.3 changed;/m);
      }
      console.log(`${name} ${op.id} refused: ${error.stderr.toString().trim()}`);
      context.steps[op.id]={outcome:'failure',outputs:{}};
    }
  }
  const writes=readFileSync(env.CALLS,'utf8').trim().split('\n').filter(Boolean);
  console.log(`${name} worker guard=${context.steps.worker_source?.outcome} writes=${writes.join(' | ') || 'none'}`);
  const healthy = [
    `attest image ${env.WORKER_DIGEST}`,
    `copy oci:${env.RUNNER_TEMP}/worker-oci docker://${env.WORKER_IMAGE}:sha-${env.GITHUB_SHA.slice(0,12)}`,
    `attest archives ${['amd64','arm64'].map(platform => {
      const path = `assets/legion-linux-${platform}.tar.gz`;
      return `${path}=${Bun.CryptoHasher.hash('sha256',readFileSync(path),'hex')}`;
    }).join(' ')}`,
    `attest binding ${env.WORKER_DIGEST}`,
    `released ${env.WORKER_DIGEST}`,
    `copy docker://${env.WORKER_IMAGE}@${env.WORKER_DIGEST} docker://${env.WORKER_IMAGE}:${env.LEGION}`,
  ];
  if (name === 'public') {
    assert.equal(context.steps.worker_source?.outputs.release_state,'public');
    assert.equal(context.steps.worker_version?.outcome,'success');
    assert.deepEqual(writes,[healthy[5]]);
  } else if (name === 'healthy') {
    assert.equal(context.steps.worker_version?.outcome,'success');
    assert.deepEqual(writes,healthy);
  } else if (transition) {
    assert.equal(context.steps[transition[0]]?.outcome,'success');
    assert.deepEqual(writes,healthy.slice(0,transition[2]));
  } else {
    assert.equal(context.steps.worker_source?.outcome,'failure');
    assert.equal(context.steps.worker_version, undefined);
    assert.deepEqual(writes,[]);
  }
  process.exit(0);
}


const locked = Bun.YAML.parse(readFileSync(`${flows}/dispatch-grant-backfill.yaml`, 'utf8'));
const reserve = locked.jobs.reserve_releases;
const reserveStep = reserve.steps.find(s => s.id === 'reserve');
const github = {event_name: 'push', ref: 'refs/heads/main', token: 'fixture', run_attempt: '2'};
const git = (...args) => execFileSync('git', args, {encoding: 'utf8'}).trim();
const sha = git('rev-parse', 'HEAD');
const skipped = {skip: 'true', superseded: 'false', notes: 'false', previous: '1.0.0', tag: '', version: ''};
const plan = {
  legion_targets: ['linux/amd64'],
  legion: {...skipped, skip: 'false', version: '1.2.4', previous: '1.2.3', tag: 'legion-v1.2.4'},
  pi_envoy: outputs('pi-envoy'), pi_legion: {tag:'', ...outputs('pi-legion')},
  pi_dispatch: {...skipped, resolved_version: '1.0.0'},
  claude_envoy: {...skipped, resolved_version: '1.0.0'},
  codex_envoy: {...skipped, resolved_version: '1.0.0'},
  pi_cipher: {...skipped, resolved_version: '1.0.0'},
  claude_code_cipher: {...skipped, resolved_version: '1.0.0'},
  codex_cipher: {...skipped, resolved_version: '1.0.0'},
  claude_code_dispatch: {...skipped, resolved_version: '1.0.0'},
  codex_dispatch: {...skipped, resolved_version: '1.0.0'},
  legion_envoy: skipped, envoy_infra: skipped,
};
const shell = (body, env) => execFileSync('bash', ['-eo','pipefail','-c',body], {
  env: {...process.env, GITHUB_SHA:sha, GITHUB_REF:github.ref, GITHUB_EVENT_NAME:github.event_name,
    GITHUB_RUN_ATTEMPT:github.run_attempt, PACKAGE_PUBLICATION:'required',
    GITHUB_WORKSPACE:process.cwd(), GITHUB_OUTPUT:'result', GITHUB_STEP_SUMMARY:'summary', ...env}, stdio:'pipe',
});
const success = outputs => ({result:'success', outputs});
const omit = {result:'skipped', outputs:{}};
function frozen(tip, plans=plan, extraEnv={}) {
  const plan_releases = success({
    worker_tip: tip,
    worker_release_key: /^[0-9a-f]{40}$/.test(tip) ? sha : '',
    planned: 'true',
    plan: JSON.stringify(plans),
    artifact_attempt: '1',
  });
  const context={github, needs:{plan_releases}};
  assert.equal(evaluate(reserve.if,context),'true');
  writeFileSync('result','');
  writeFileSync('reserved','');
  shell(reserveStep.run,{...project(reserveStep.env,context),...extraEnv});
  const reserve_releases=success(project(reserve.outputs,{github,steps:{reserve:{outputs:outputs('result')}}}));
  const exposed=Object.entries(locked.on.workflow_call.outputs).map(([key,obj])=>[key,evaluate(obj.value,{jobs:{plan_releases,reserve_releases}})]);
  return success(Object.fromEntries(exposed));
}
function gate(id, plan_and_reserve) {
  return evaluate(jobs[id].if,{github,inputs:{},needs:{plan_and_reserve,daemon_rollback:success({}),image_source:success({commit:sha})}});
}
const invalidSharedPlan = {...plan, legion_envoy: {...skipped, previous: 'invalid'}};
assert.throws(() => frozen('not-a-tip', invalidSharedPlan),
  error => error.status === 5 && error.stderr.toString().includes('invalid frozen release plan'));
assert.equal(readFileSync('reserved','utf8'),'');
for (const [tip, proofFailed] of [[git('rev-parse','HEAD^'),false], ['superseded',false], ['unavailable',true], ['not-a-tip',true]]) {
  const stale=frozen(tip);
  assert.equal(readFileSync('reserved','utf8'),'pi-envoy-v1.0.1\n');
  assert.equal(JSON.parse(stale.outputs.plan).worker_proof_failed, proofFailed);
  assert.equal(gate('pi_envoy_build',stale),'true');
  for (const id of ['worker_image','legion_build']) assert.equal(gate(id,stale),'false');
}
const unreadable = frozen(sha, plan, {BREAK_WORKER_TIP:'true'});
assert.equal(readFileSync('reserved','utf8'),'pi-envoy-v1.0.1\n');
assert.equal(JSON.parse(unreadable.outputs.plan).worker_proof_failed,true);
assert.equal(gate('pi_envoy_build',unreadable),'true');
assert.equal(gate('worker_image',unreadable),'false');
const plan_and_reserve=frozen(sha);
assert.equal(plan_and_reserve.outputs.artifact_attempt, '1');
assert.equal(plan_and_reserve.outputs.reservation_attempt, '2');
assert.equal(plan_and_reserve.outputs.pi_dispatch_state, 'skipped');
assert.equal(readFileSync('reserved','utf8'),'legion-v1.2.4\npi-envoy-v1.0.1\n');
const needs={plan_and_reserve,daemon_rollback:success({}),pi_envoy_build:success({}),pi_legion_build:omit,pi_dispatch_build:omit,claude_envoy_build:omit,
  codex_envoy_build:omit,pi_cipher_build:omit,claude_code_cipher_build:omit,codex_cipher_build:omit,claude_code_dispatch_build:omit,codex_dispatch_build:omit,dist_build:omit};
const env = {RELEASE_PLAN:plan_and_reserve.outputs.plan};
for (const id of ['worker_image','legion_build']) assert.equal(gate(id,plan_and_reserve),'true');
const image=jobs.worker_image.steps.find(s=>s.id==='image');
writeFileSync('result','');
shell(image.run,project(image.env,{env,github,steps:{}}));
const steps={image:{outputs:outputs('result')},archive:{outputs:{digest:'sha256:'+'8'.repeat(64)}},upload_worker:{outputs:{'artifact-id':'57'}}};
needs.worker_image=success(project(jobs.worker_image.outputs,{github,needs,steps}));
assert.equal(needs.worker_image.outputs.artifact_attempt, '2');
needs.legion_build=success({});
for (const [,name] of JSON.stringify(publication).matchAll(/fromJSON\(inputs\.builds\)\.(\w+)/g)) {
  assert.ok(jobs.publish.needs.includes(name) && jobs[name] && needs[name], 'missing publisher dependency '+name);
}
function validate(inputs) {
  const builds=evaluate(jobs.publish.with.builds,{needs:inputs});
  const validate=step('validated');
  shell(validate.run,project(validate.env,{inputs:{builds}}));
  return {builds};
}
function validateWorkerBuild(inputs) {
  const validate = signer.steps.find(s => s.id === 'worker_build');
  shell(validate.run, project(validate.env, {inputs}));
}
for (const key of Object.keys(needs.worker_image.outputs).filter(key => key !== 'artifact_id')) {
  const broken=structuredClone(needs);
  delete broken.worker_image.outputs[key];
  const inputs = validate(broken);
  assert.throws(() => validateWorkerBuild(inputs),
    {status: 1}, 'worker writer accepted a missing '+key);
}
for (const artifact_attempt of ['', '0', '01', '3', '../foreign']) {
  const broken = structuredClone(needs);
  broken.worker_image.outputs.artifact_attempt = artifact_attempt;
  const inputs = validate(broken);
  assert.throws(() => validateWorkerBuild(inputs),
    {status: 1}, 'worker writer accepted attempt ' + artifact_attempt);
}
const origin = step('worker_origin');
for (const artifact_id of [undefined, '', '0', '01', '../foreign']) {
  const broken = structuredClone(needs);
  broken.worker_image.outputs.artifact_id = artifact_id;
  const inputs = validate(broken);
  validateWorkerBuild(inputs);
  assert.throws(() => shell(origin.run, project(origin.env, {inputs})),
    error => error.status === 1 && error.stderr.toString().includes('no valid archive artifact ID'));
}
const carried = structuredClone(needs);
carried.worker_image.outputs.artifact_attempt = '1';
writeFileSync('result', '');
const carriedInputs = validate(carried);
validateWorkerBuild(carriedInputs);
shell(origin.run, project(origin.env, {inputs: carriedInputs}));
assert.equal(step('worker_archive').with['digest-mismatch'], 'error');
assert.equal(project({'artifact-ids':step('worker_archive').with['artifact-ids']},
  {steps:{worker_origin:{outputs:outputs('result')}}})['artifact-ids'], '57');
const inputs=validate(needs);
validateWorkerBuild(inputs);
console.log('PASS: worker build outputs gate the signer while independent package validation succeeds');
validate({...needs, worker_image: omit});

const expiredTip = outputs('expired-proof').tip;
assert.equal(expiredTip, 'unavailable');
const independent = frozen(expiredTip);
const independentInputs = validate({...needs, plan_and_reserve: independent, worker_image: omit, legion_build: omit});
assert.equal(gate('worker_image', independent), 'false');
assert.equal(gate('pi_envoy_build', independent), 'true');
assert.equal(readFileSync('reserved', 'utf8'), 'pi-envoy-v1.0.1\n');
git('tag', 'pi-envoy-v1.0.1', sha);
const publishContext = {
  github, inputs: independentInputs, needs: {freshness: success({tip: expiredTip})}, steps: {},
  env: project(packageSigner.env, {inputs:independentInputs}),
};
writeFileSync('result', '');
shell(step('source').run, project(step('source').env, publishContext));
publishContext.steps = {
  source: {outcome: 'success', outputs: outputs('result')},
  npm: {outcome: 'success'}, pi_envoy_package: {outcome: 'success'}, download_pi_envoy_notes: {outcome: 'success'},
};
assert.equal(publishContext.steps.source.outputs.current, 'false');
assert.equal(evaluate(step('pi_envoy').if, publishContext), 'true');
cancelled = true;
assert.equal(evaluate(step('pi_envoy').if, publishContext), 'false');
cancelled = false;
mkdirSync('packages/pi-envoy-tarball', {recursive: true});
writeFileSync('packages/pi-envoy-tarball/pi-envoy.tgz', 'checked package\n');
function publishPi(context) {
  const temp=mkdtempSync(process.cwd()+'/pi-writer.');
  mkdirSync(temp+'/packages');
  cpSync('packages/pi-envoy-tarball',temp+'/packages/pi-envoy-tarball',{recursive:true});
  const writer = step('pi_envoy');
  shell(writer.run,{...project(packageSigner.env,context),...project(writer.env,context),RUNNER_TEMP:temp});
}
publishPi(publishContext);
assert.equal(readFileSync('independent-writes', 'utf8'), 'npm @sjawhar/pi-envoy@1.0.1\nrelease pi-envoy-v1.0.1\n');

const report = packageSigner.steps.find(s => s.name?.startsWith('Report a worker failure'));
const reportInputs = validate({...needs, worker_image: {...omit, result: 'cancelled'}});
const reportContext = {
  inputs: reportInputs,
  needs: {freshness: success({tip: sha})},
  steps: {validated: {outcome: 'success'}},
  env: project(packageSigner.env, {inputs: reportInputs}),
};
assert.equal(evaluate(report.if, reportContext), 'true');
assert.throws(() => shell(report.run, project(report.env, reportContext)),
  error => error.status === 1 && error.stderr.toString().includes('The worker build did not finish.'));
cancelled = true;
assert.equal(evaluate(report.if, reportContext), 'false');
cancelled = false;

const condition = target => target.if ?? 'success()';
let prerequisitesSucceeded = true;
const successFunction = {name:'success',minArgs:0,maxArgs:0,call:()=>new data.BooleanData(prerequisitesSucceeded && !cancelled)};
statuses.push(successFunction);
functions.set('success', successFunction);
const failures = [];
function checkControl(name, test) {
  try { test(); console.log(`PASS: ${name}`); }
  catch (error) { failures.push(name); console.error(`FAIL: ${name}: ${error.message}`); }
}
git('tag','-f','legion-v1.2.4',sha);
const healthyFreshness = success({tip:sha, worker_release_key:sha});
for (const [name, freshness] of [
  ['failed freshness checkout', {result:'failure',outputs:{}}],
  ['exhausted freshness job', {result:'cancelled',outputs:{}}],
  ['lost freshness output', success({})],
  ['missing release key', success({tip:sha})],
]) {
  checkControl(name, () => {
    const context = {github,inputs,needs:{freshness},steps:{validated:{outcome:'success'}},env:{...project(signer.env,{inputs}),...project(packageSigner.env,{inputs})}};
    prerequisitesSucceeded = freshness.result === 'success';
    assert.equal(evaluate(condition(packageSigner),context), 'true', 'independent writer was suppressed');
    cancelled=true;
    try { assert.equal(evaluate(condition(packageSigner),context), 'false'); } finally { cancelled=false; }
    writeFileSync('result','');
    if (freshness.result !== 'success') {
      writeFileSync('independent-writes','');
      assert.throws(() => shell(step('source').run, project(step('source').env,context)),
        error => error.status === 1 && error.stderr.toString().includes('The shared release proof did not complete.'));
      context.steps.source={outcome:'failure',outputs:{}};
      assert.equal(evaluate(step('pi_envoy').if,context),'false');
      assert.equal(readFileSync('independent-writes','utf8'),'');
      return;
    }
    shell(step('source').run, project(step('source').env,context));
    context.steps.source={outcome:'success',outputs:outputs('result')};
    assert.equal(context.steps.source.outputs.current,'false');
    context.steps.npm={outcome:'success'};
    context.steps.pi_envoy_package={outcome:'success'};
    context.steps.download_pi_envoy_notes={outcome:'success'};
    assert.equal(evaluate(step('pi_envoy').if,context),'true');
    writeFileSync('independent-writes','');
    publishPi(context);
    assert.equal(readFileSync('independent-writes','utf8'),'npm @sjawhar/pi-envoy@1.0.1\nrelease pi-envoy-v1.0.1\n');
    assert.equal(evaluate(step('worker_registry').if,context),'false');
    assert.equal(evaluate(report.if,context),'true','missing worker proof was reported green');
    assert.throws(() => shell(report.run,project(report.env,context)),
      error => error.status === 1 && error.stderr.toString().includes('The worker input proof failed.'));
  });
}
checkControl('malformed shared data after a failed worker checkout', () => {
  writeFileSync('.github/workflows/release.yaml','jobs: []\n');
  git('add','.github/workflows/release.yaml');
  git('commit','-qm','malform the shared workflow on main');
  const context = {github,inputs,env:project(packageSigner.env,{inputs}),needs:{freshness:{result:'failure',outputs:{}}},steps:{
    validated:{outcome:'success'}, npm:{outcome:'success'}, pi_envoy_package:{outcome:'success'},
  }};
  try {
    writeFileSync('result','');
    writeFileSync('independent-writes','');
    assert.throws(() => shell(step('source').run,project(step('source').env,context)));
    assert.equal(readFileSync('result','utf8'),'');
    context.steps.source={outcome:'failure',outputs:{}};
    assert.equal(evaluate(step('pi_envoy').if,context),'false');
    assert.equal(readFileSync('independent-writes','utf8'),'');
  } finally {
    git('reset','--hard',sha);
  }
});
function independentSource(name, expectPi, freshness=healthyFreshness, extraEnv={}) {
  const context = {github,inputs,needs:{freshness},env:{...project(signer.env,{inputs}),...project(packageSigner.env,{inputs})},steps:{
    validated:{outcome:'success'}, npm:{outcome:'success'}, pi_envoy_package:{outcome:'success'},
    download_pi_envoy_notes:{outcome:'success'},
  }};
  writeFileSync('result','');
  writeFileSync('independent-writes','');
  try {
    shell(step('source').run,{...project(step('source').env,context),...extraEnv});
    context.steps.source={outcome:'success',outputs:outputs('result')};
  } catch (error) {
    assert.equal(typeof error.status,'number');
    console.log(`${name} source refused: ${error.stderr.toString().trim()}`);
    context.steps.source={outcome:'failure',outputs:{}};
  }
  if (evaluate(step('pi_envoy').if,context) === 'true') {
    publishPi(context);
  }
  const writes=readFileSync('independent-writes','utf8');
  console.log(`${name} source=${context.steps.source.outcome} pi=${writes.trim().replaceAll('\n',' | ') || 'none'}`);
  assert.equal(writes,expectPi ? 'npm @sjawhar/pi-envoy@1.0.1\nrelease pi-envoy-v1.0.1\n' : '');
  assert.equal(evaluate(step('worker_registry').if,context),'false');
  if (expectPi) assert.equal(evaluate(report.if,context),'true');
}
checkControl('worker tip read error leaves valid independent packages publishable', () => {
  independentSource('worker tip read error',true,healthyFreshness,{BREAK_WORKER_TIP:'true'});
});
checkControl('missing worker reservation leaves valid independent packages publishable', () => {
  git('tag','-d','legion-v1.2.4');
  try { independentSource('missing worker reservation',true); }
  finally { git('tag','legion-v1.2.4',sha); }
});
checkControl('moved worker reservation leaves valid independent packages publishable', () => {
  git('tag','-f','legion-v1.2.4',git('rev-parse','HEAD^'));
  try { independentSource('moved worker reservation',true); }
  finally { git('tag','-f','legion-v1.2.4',sha); }
});
for (const [name,freshness] of [['stale',healthyFreshness],['unavailable',success({tip:'unavailable'})]]) {
  checkControl(`malformed shared release paths after ${name} proof refuse Pi`, () => {
    const file='.github/release-version-args.json';
    const args=JSON.parse(readFileSync(file,'utf8'));
    args.pi_envoy.paths=[];
    writeFileSync(file,JSON.stringify(args));
    git('add',file);
    git('commit','-qm','advance main with malformed independent release paths');
    try {
      independentSource(`${name} worker with malformed paths`,false,freshness);
    } finally {
      git('reset','--hard',sha);
    }
  });
}
mkdirSync('docs',{recursive:true});
writeFileSync('docs/next.md','documentation\n');
git('add','docs/next.md');
git('commit','-qm','advance main with documentation only');
const staleContext = {github,inputs,needs:{freshness:healthyFreshness,publish:successReceipt(sha,sha)},
  steps:{validated:{outcome:'success'}},env:{...project(signer.env,{inputs}),...project(packageSigner.env,{inputs})}};
checkControl('stale proof before the first writer guard', () => {
  writeFileSync('result','');
  shell(step('source').run,project(step('source').env,staleContext));
  staleContext.steps.source={outcome:'success',outputs:outputs('result')};
  assert.equal(staleContext.steps.source.outputs.current,'false');
  assert.equal(evaluate(step('worker_registry').if,staleContext),'false');
  assert.equal(evaluate(report.if,staleContext),'true','stale reservation was reported green');
});
checkControl('stale proof at the archive and image writer guard', () => {
  writeFileSync('result','');
  assert.throws(() => shell(step('worker_source').run,project(step('worker_source').env,staleContext)),
    error => error.status === 1, 'stale reservation was reported green');
  assert.equal(outputs('result').current,'false');
});
git('update-ref','refs/heads/main',sha);
assert.deepEqual(failures,[]);

const accepted=project(signer.env,{inputs});
assert.equal(accepted.ACCEPTED_PI_ENVOY,'1.0.1');
assert.equal(accepted.ACCEPTED_PI_LEGION,'2.0.0');
assert.equal(accepted.ACCEPTED_PI_DISPATCH,'1.0.0');
const noBuild=frozen(sha,{...plan,legion:skipped});
validate({...needs,plan_and_reserve:noBuild,worker_image:omit,legion_build:omit});
assert.equal(gate('worker_image',noBuild),'false');
assert.equal(gate('legion_build',noBuild),'false');
const allSkipped = frozen(sha, {...plan, legion: skipped, pi_envoy: plan.pi_legion});
assert.equal(gate('worker_repair_check', allSkipped), 'true');
assert.equal(gate('worker_repair_check', plan_and_reserve), 'false');
for (const missing of ['true', 'false']) {
  const skippedRun = {plan_and_reserve: allSkipped, daemon_rollback: success({}), worker_repair_check: success({missing})};
  assert.equal(evaluate(jobs.publish.if, {github, needs: skippedRun}), missing);
  skippedRun.daemon_rollback.result = 'failure';
  assert.equal(evaluate(jobs.publish.if, {github, needs: skippedRun}), 'false');
}
for (const [producer,consumer] of [
  ['worker_origin','worker_registry'],
  ['worker_registry','select_legion_assets'], ['select_legion_assets','download_legion_assets'],
  ['download_legion_assets','legion_assets'],
  ['legion_assets','held'], ['held','worker_archive'], ['worker_archive','worker_layout'],
  ['worker_layout','worker_source'], ['worker_source','worker_bundles'],
  ['worker_bundles','worker_bundle_names'], ['worker_bundle_names','worker_attest_source'],
  ['worker_source','worker_attest_source'], ['worker_attest_source','worker_attest'], ['worker_bundle_names','worker'],
  ['worker_attest','worker'], ['worker','legion_attest_source'], ['legion_attest_source','legion_attest'],
  ['legion_attest','worker_release_binding'], ['worker_release_binding','worker_release_attest_source'],
  ['worker_release_attest_source','worker_release_attest'],
  ['worker_release_attest','legion_draft_body'], ['legion_draft_body','legion_release'],
  ['legion_release','legion_draft_attest'],
  ['legion_draft_attest','legion_finish'], ['legion_finish','worker_version'],
]) {
  const steps = {};
  for (const previous of signer.steps.slice(0,signer.steps.indexOf(step(consumer)))) {
    if(previous.id) steps[previous.id]={outcome:'success',outputs:{}};
  }
  steps.source.outputs={current:'true',pi_envoy:'true',pi_legion:'true',pi_dispatch:'true',claude:'true'};
  if (steps.held) steps.held.outputs.present='false';
  if (steps.worker_source) steps.worker_source.outputs={current:'true',release_state:'missing'};
  if (steps.worker_bundle_names) steps.worker_bundle_names.outputs.digest=accepted.WORKER_DIGEST;
  const context={inputs,env:accepted,steps};
  assert.equal(evaluate(step(consumer).if,context),'true',consumer+' blocked a complete release');
  steps[producer].outcome='failure';
  assert.equal(evaluate(step(consumer).if,context),'false',consumer+' accepted failed '+producer);
}
const resumeBuilds = JSON.parse(inputs.builds);
const resumePlan = JSON.parse(resumeBuilds.plan_and_reserve.outputs.plan);
resumePlan.legion.notes = 'true';
resumeBuilds.plan_and_reserve.outputs.plan = JSON.stringify(resumePlan);
const resume = {
  inputs: {builds:JSON.stringify(resumeBuilds)}, env:accepted,
  steps: {
    source:{outcome:'success',outputs:{current:'true'}}, worker_registry:{outcome:'success'},
    worker_source:{outcome:'success',outputs:{current:'true',release_state:'draft',draft_id:'441'}},
    held:{outcome:'success',outputs:{present:'true',digest:accepted.WORKER_DIGEST}},
    worker_bundle_names:{outcome:'success',outputs:{digest:accepted.WORKER_DIGEST}},
  },
};
const admits = id => evaluate(step(id).if,resume);
assert.equal(admits('select_legion_assets'),'true');
assert.equal(admits('legion_notes_origin'),'false');
assert.equal(admits('worker_bundles'),'true');
assert.equal(admits('legion_release'),'false');
assert.equal(admits('legion_finish'),'true');
resume.steps.held.outputs.present = 'false';
assert.equal(admits('worker_bundles'),'false');
assert.equal(admits('legion_finish'),'false');
resume.steps.worker_source.outputs.release_state = 'missing';
assert.equal(admits('legion_notes_origin'),'true');
assert.equal(admits('worker_bundles'),'false');
resume.steps.legion_notes = {outcome:'success'};
assert.equal(admits('worker_bundles'),'true');
console.log('PASS: existing drafts use the held image and signed receipt while new drafts require their planned notes');

const builds = jobs.worker_image.steps.filter(s => s.uses?.startsWith('docker/build-push-action@'));
function producer(type, path) {
  const build = builds.find(s => {
    const fields = (s.with?.outputs ?? '').split(',');
    return fields.includes('type=' + type) && fields.includes('dest=${{ runner.temp }}/' + path);
  });
  assert.ok(build, 'no producer for ' + path);
  return build;
}
const contractBuild = producer('local', 'worker-contract');
const fullBuild = producer('oci', 'worker.oci.tar');
const upload = jobs.worker_image.steps.find(s => s.with?.path === '${{ runner.temp }}/worker.oci.tar');
const [contract, imageExport] = [contractBuild.with, fullBuild.with];
for (const file of ['warm', ...readdirSync('.').filter(name => name.startsWith('cold-'))]) {
  const values = { steps: { image: steps.image, cache: { outputs: outputs(file) } } };
  for (const [name, build] of Object.entries({contract, imageExport})) {
    const ref = build['cache-from'] ? evaluate(build['cache-from'], values) : '';
    assert.equal(ref, file === 'warm' ? `type=registry,ref=${verifiedImage}` : '', name + ' cache input for ' + file);
  }
}
const labels = imageExport.labels.split('\n').filter(line => line.startsWith('dev.legion.omp-version='));
assert.equal(labels.length, 1);
assert.equal(evaluate(labels[0].split('=')[1], {steps}), '1.2.3', 'installed version label');
console.log('PASS: plugin plans reach the signer, failed prerequisites block publication and only verified cache reaches both builds');

const workerStep = id => jobs.worker_image.steps.find(s => s.id === id);
const metadata = workerStep('daemon_api');
shell('mkdir -p worker-contract\nprintf "2 4\\n" > worker-contract/contract-range');
writeFileSync('result', '');
shell(metadata.run, { ...project(metadata.env, {steps}), RUNNER_TEMP:process.cwd() });
assert.equal(readFileSync('result', 'utf8'),
  'labels<<EOF\ndev.legion.pi-envoy-version=1.0.1\ndev.legion.pi-legion-version=2.0.0\ndev.legion.pi-dispatch-version=1.0.0\n' +
  'dev.legion.daemon-api-floor=2\ndev.legion.daemon-api-version=4\nEOF\n');
assert.equal(evaluate(imageExport['cache-to'], {github}), 'type=inline');
shell(workerStep('worker_start').run, {RUNNER_TEMP: process.cwd()});
assert.match(readFileSync('worker-start', 'utf8'), /^\d+\n$/);
const budgetNow = 2000;
writeFileSync('fixture-uptime', `${budgetNow}.00 0.00\n`);
function budget(phase, elapsed) {
  const step = workerStep(`${phase}_budget`);
  rmSync('worker-start', {force:true});
  if (elapsed !== null) {
    writeFileSync('worker-start', `${typeof elapsed === 'number' ? budgetNow - elapsed : elapsed}\n`);
  }
  writeFileSync('result', '');
  assert.equal(step.run, '"$GITHUB_WORKSPACE/.github/scripts/release-worker-build-budget.sh"');
  const body = readFileSync(`${flows}/../scripts/release-worker-build-budget.sh`, 'utf8');
  assert.equal(body.split('/proc/uptime').length, 2);
  const log = shell(body.replace('/proc/uptime', '"$RUNNER_TEMP/fixture-uptime"'),
    {RUNNER_TEMP:process.cwd(), GITHUB_RUN_ID:'23',
    MAX_MINUTES:String(step.env.MAX_MINUTES), RECORD_EXPORT_DEADLINE:step.env.RECORD_EXPORT_DEADLINE ?? '',
    RECORD_UPLOAD_DEADLINE:step.env.RECORD_UPLOAD_DEADLINE ?? ''}).toString();
  return {log, outputs:outputs('result')};
}
for (const [phase, action, elapsed, wanted] of [
  ['contract', contractBuild, 220, '7'], ['build', fullBuild, 469, '15'],
  ['build', fullBuild, 1420, '1'],
  ['upload', upload, 1225, '3'], ['upload', upload, 1420, '1'],
]) {
  const deadline = budget(phase,elapsed);
  const context = {github,steps:{[`${phase}_budget`]:deadline}};
  assert.equal(evaluate(action['timeout-minutes'],context),wanted,phase);
  assert.equal(deadline.log, phase === 'build'
    ? `Worker image export deadline: run=23 attempt=2 source=${sha} minutes=${wanted}\n`
    : phase === 'upload'
      ? `Worker archive upload deadline: run=23 attempt=2 source=${sha} minutes=${wanted}\n`
      : '');
}
for (const [elapsed, message] of [
  [1450, 'insufficient time'], [null, 'start time'], ['invalid', 'start time'], [-3600, 'start time'],
]) {
  assert.throws(() => budget('upload',elapsed),
    error => error.status === 1 && error.stderr.toString().includes(message));
}
const manual = {github:{event_name:'workflow_dispatch'},steps:{}};
assert.equal(evaluate(metadata.if, manual), 'false');
assert.equal(evaluate(imageExport['cache-to'], manual), '');
assert.equal(evaluate(workerStep('worker_start').if,manual),'false');
for (const phase of ['contract', 'build', 'upload']) {
  assert.equal(evaluate(workerStep(`${phase}_budget`).if,manual),'false');
}
assert.equal(evaluate(fullBuild['timeout-minutes'],manual),'30');
assert.equal(evaluate(upload['timeout-minutes'],manual),'30');
console.log('PASS: elapsed setup and build time bounds the next worker step without changing manual builds');
