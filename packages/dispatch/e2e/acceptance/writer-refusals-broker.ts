import { writeFileSync } from "node:fs";

import { newBrokerKey, projectDaemonToken } from "../fake-broker-proof";

async function mint(keyFile: string, project: string, person: string) {
  const key = await newBrokerKey();
  writeFileSync(keyFile, JSON.stringify(key), { mode: 0o600 });
  process.stdout.write(await projectDaemonToken(key, project, person));
}

const [keyFile, project, person, ...rest] = Bun.argv.slice(2);
if (keyFile === undefined || project === undefined || person === undefined || rest.length > 0) {
  console.error("usage: bun writer-refusals-broker.ts KEY PROJECT PERSON");
  process.exit(2);
}
mint(keyFile, project, person).catch((error: unknown) => {
  console.error(error);
  process.exit(1);
});
