import { pageWritable } from "../../schema-admission";

const cases: { build: string; rows: string }[] = await Bun.stdin.json();
const results = await Promise.all(
  cases.map(({ build, rows }) =>
    pageWritable(async () => rows, "b", "a", { buildB: build, envoyDir: "" })
  )
);
process.stdout.write(JSON.stringify(results));
