import fs from 'node:fs';
const [root, checksPath] = process.argv.slice(2);
const manifest = JSON.parse(fs.readFileSync(`${root}/tests/models/manifest.json`, 'utf8'));
const model = manifest.models.find(m => m.id === 'm-pod');
if (!model) throw new Error('manifest has no m-pod entry');
const checks = JSON.parse(fs.readFileSync(checksPath, 'utf8'));
const expected = model.properties.map(p => `m-pod ${p.name}`).sort();
const actual = checks.filter(c => c.runner === 'models' && c.selector.startsWith('m-pod ')).map(c => c.selector).sort();
if (JSON.stringify(actual) !== JSON.stringify(expected)) {
 console.error(JSON.stringify({expected,actual}, null, 2));
 process.exit(1);
}
console.log(`formal-models selectors equal all ${expected.length} m-pod manifest properties, with no duplicates`);
