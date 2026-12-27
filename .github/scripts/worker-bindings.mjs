import assert from 'node:assert/strict';
import { readFileSync, readdirSync } from 'node:fs';
import { execFileSync } from 'node:child_process';

const { Lexer, Parser, Evaluator, data } = await import(process.env.LEGION_ACTIONS_EXPRESSIONS);
const [, , flows, verifiedImage] = process.argv;
const jobs = Bun.YAML.parse(readFileSync(`${flows}/release-ordered.yaml`, 'utf8')).jobs;
const signer = Bun.YAML.parse(readFileSync(`${flows}/worker-image.yaml`, 'utf8')).jobs.publish;
const step = id => signer.steps.find(s => s.id === id);
const statuses = ['always', 'cancelled'].map(name => ({
  name, minArgs: 0, maxArgs: 0, call: () => new data.BooleanData(name === 'always'),
}));
const functions = new Map(statuses.map(f => [f.name, f]));

function evaluate(expression, context) {
  const text = expression.trim().replace(/^\$\{\{/, '').replace(/\}\}$/, '');
  const tree = new Parser(new Lexer(text).lex().tokens, Object.keys(context), statuses).parse();
  return new Evaluator(tree, JSON.parse(JSON.stringify(context), data.reviver), functions).evaluate().coerceString();
}

function outputs(file) {
  return Object.fromEntries(readFileSync(file, 'utf8').trim().split('\n').map(line => {
    const i = line.indexOf('=');
    return [line.slice(0, i), line.slice(i + 1)];
  }));
}

const producers = JSON.parse(readFileSync('full.json', 'utf8'));
const project = (values, context) => Object.fromEntries(
  Object.entries(values).map(([key, expr]) => [key, evaluate(expr, context)]),
);
const needs = Object.fromEntries(jobs.publish.needs.map(name => [name, producers[name]]));
for (const [, name] of JSON.stringify(signer).matchAll(/fromJSON\(inputs\.builds\)\.(\w+)/g)) {
  assert.ok(needs[name] && jobs[name], `publisher needs missing producer ${name}`);
}
const plan = needs.plan_legion;
plan.outputs = project(jobs.plan_legion.outputs, {
  steps: { version: { outputs: plan.outputs }, plugins: { outputs: outputs('embedded') } },
});
needs.legion_build.outputs = project(jobs.legion_build.outputs, { needs });
needs.worker_image.outputs = project(jobs.worker_image.outputs, {
  needs, steps: { image: { outputs: outputs('warm') }, archive: { outputs: needs.worker_image.outputs } },
});
for (const name of ['pi_envoy', 'pi_legion']) {
  const job = `${name}_build`;
  const context = { steps: { version: { outputs: outputs(name) } } };
  needs[job].outputs = project(jobs[job].outputs, context);
}
const inputs = { builds: evaluate(jobs.publish.with.builds, { needs }) };
const env = project(signer.env, { inputs });
assert.equal(env.ACCEPTED_PI_ENVOY, '1.0.1', 'the changed plugin must reach the signer');
assert.equal(env.ACCEPTED_PI_LEGION, '2.0.0', 'the skipped plugin must retain its public version');
for (const id of ['worker_pair', 'legion_pair']) {
  const consumer = step(id);
  const pair = project(consumer.env, { inputs });
  execFileSync('bash', ['-eo', 'pipefail', '-c', consumer.run], { env: { ...process.env, ...env, ...pair } });
}
execFileSync('bash', ['-eo', 'pipefail', '-c', step('validated').run], { env: { ...process.env, BUILDS: inputs.builds } });

for (const [producer, consumer] of [
  ['pi_envoy', 'worker_pair'], ['worker_pair', 'held'], ['held', 'worker_archive'], ['worker_archive', 'worker_layout'],
  ['worker_layout', 'worker_attest'], ['worker_attest', 'worker_reservation'], ['worker_reservation', 'worker'],
  ['worker', 'legion_pair'], ['legion_pair', 'legion_assets'], ['legion_assets', 'legion_attest'],
  ['legion_attest', 'legion_release'],
  ['legion_release', 'worker_version'],
]) {
  const steps = {};
  for (const previous of signer.steps.slice(0, signer.steps.indexOf(step(consumer)))) {
    if (previous.id) steps[previous.id] = { outcome: 'success', outputs: {} };
  }
  steps.source.outputs.current = 'true';
  if (steps.held) steps.held.outputs.present = 'false';
  assert.ok(steps[producer]?.outcome, `${consumer} precedes ${producer}`);
  const context = { inputs, env, steps };
  const condition = step(consumer).if;
  assert.equal(evaluate(condition, context), 'true', `${consumer} blocked a complete release`);
  steps[producer].outcome = 'failure';
  assert.equal(evaluate(condition, context), 'false', `${consumer} accepted a failed ${producer}`);
  steps[producer].outcome = 'success';
}

const builds = jobs.worker_image.steps.filter(s => s.uses?.startsWith('docker/build-push-action@'));
assert.equal(builds.length, 2);
for (const file of ['warm', ...readdirSync('.').filter(name => name.startsWith('cold-'))]) {
  const values = { steps: { image: { outputs: outputs(file) } } };
  for (const build of builds) {
    const ref = evaluate(build.with['cache-from'], values);
    assert.equal(ref, file === 'warm' ? `type=registry,ref=${verifiedImage}` : '', `cache input for ${file}`);
  }
  const labels = builds.at(-1).with.labels.split('\n').filter(line => line.startsWith('dev.legion.omp-version='));
  assert.equal(labels.length, 1);
  assert.equal(evaluate(labels[0].split('=')[1], values), '1.2.3', 'installed version label');
}
console.log('PASS: plugin plans reach the signer, failed prerequisites block publication and only verified cache reaches both builds');
