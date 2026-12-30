import { splitDatabaseUrl, withDatabase } from "@legion/dispatch-e2e/pg-url";
import { options } from "./options";

export async function sql(statement: string): Promise<string> {
  const { url, password } = splitDatabaseUrl(
    withDatabase(options.databaseUrl, options.databaseName)
  );
  const child = Bun.spawn(
    ["psql", url, "-X", "-q", "-v", "ON_ERROR_STOP=1", "-tA", "-c", statement],
    {
      env: password === undefined ? process.env : { ...process.env, PGPASSWORD: password },
      stderr: "pipe",
      stdout: "pipe",
    }
  );
  const [out, err, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  if (code !== 0) throw new Error(`psql: ${err.trim()}`);
  return out.trim();
}
