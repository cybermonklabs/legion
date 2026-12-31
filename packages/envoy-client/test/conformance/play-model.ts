import { createListenerModel } from "../listener-model";
const scenarios = JSON.parse(await Bun.file(process.argv[2]!).text());
const model = createListenerModel();
const lines: string[] = [];
for (const s of scenarios) {
  for (const [step, call] of s.steps.entries()) {
    const answer = await model.fetchFor("p")(`http://l.test${call.path}`, {
      method: call.method,
      ...(call.body === undefined ? {} : { body: JSON.stringify(call.body), headers: { "Content-Type": "application/json" } }),
    });
    const rows: Record<string, readonly string[]> = {};
    for (const id of s.sessions) { const row = model.row(id); if (row) rows[id] = row.topics; }
    lines.push(JSON.stringify({ scenario: s.name, step, status: answer.status, body: await answer.text(), rows }));
  }
}
await Bun.write(process.argv[3]!, lines.join("\n") + "\n");
console.log(lines.length);
