import { type ExportFence, fenceColumn, readExportFence } from "./production-read-evidence";
import { requireEvidence, UnknownEvidence } from "./production-read-receipt";
import type { ProductionRoute } from "./production-route";

const header = Buffer.from(`${fenceColumn}\n`);
const footer = Buffer.from("\n(1 row)\n");

export const exportPsqlOptions =
  "-c default_transaction_read_only=on -c default_transaction_isolation=read\\ committed";

export const exportPsqlArgs = [
  "-X",
  "-q",
  "-w",
  "-v",
  "ON_ERROR_STOP=1",
  "--single-transaction",
  "-A",
  "-F",
  "\t",
  "-P",
  "footer=on",
  "-P",
  "null=NULL",
  "-P",
  "pager=off",
  "-f",
  "-",
] as const;

function readFenceRow(stdout: Buffer, start: number, position: keyof ExportFence) {
  const jsonStart = start + header.length;
  const end = stdout.indexOf(10, jsonStart);
  requireEvidence(
    stdout.subarray(start, jsonStart).equals(header) &&
      end > jsonStart &&
      stdout.subarray(end, end + footer.length).equals(footer),
    `the PostgreSQL output has no complete ${position} export fence`
  );
  let value: unknown;
  try {
    value = JSON.parse(
      new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(
        stdout.subarray(jsonStart, end)
      )
    );
  } catch {
    throw new UnknownEvidence(`the PostgreSQL ${position} export fence is not JSON`);
  }
  return { value, next: end + footer.length };
}

/** The approved SELECT cannot print a line that consists of a fence column label. */
export function splitPsqlOutput(stdout: Buffer): { raw: Buffer; exportFence: ExportFence } {
  const before = readFenceRow(stdout, 0, "before");
  const end = stdout.indexOf(`\n${fenceColumn}\n`, before.next) + 1;
  requireEvidence(
    end > before.next,
    "the PostgreSQL output is missing the export or its after fence"
  );
  const after = readFenceRow(stdout, end, "after");
  requireEvidence(
    after.next === stdout.length,
    "unexpected bytes after the PostgreSQL export fence"
  );
  return {
    raw: stdout.subarray(before.next, end),
    exportFence: readExportFence({ before: before.value, after: after.value }),
  };
}

export function controllerConnectionGuard({
  host,
  port,
  name,
  login,
}: ProductionRoute["database"]) {
  return `set +x
expected_connection='host=${host} port=${port} dbname=${name} user=${login} sslmode=require'
if [[ \${connection-$expected_connection} != "$expected_connection" ]]; then
  printf '%s\\n' 'Use only the approved production read connection.' >&2
  exit 1
fi
readonly connection="$expected_connection"`;
}

export function controllerReadRecipe(sqlSha256: string) {
  requireEvidence(/^[0-9a-f]{64}$/u.test(sqlSha256), "the read SQL has no verified digest");
  const flags = exportPsqlArgs.map((arg) => (arg === "\t" ? "$'\\t'" : arg)).join(" ");
  return `cp -- "$read_sql" "$d/read.sql" || exit 1
printf '%s  %s\\n' '${sqlSha256}' "$d/read.sql" | sha256sum --check --status || exit 1

psql_status=0
env -i PATH="$PATH" LC_ALL=C PGPASSFILE="$d/pgpass" \\
  PGOPTIONS='${exportPsqlOptions} -c search_path=pg_catalog,public,pg_temp' \\
  psql ${flags} -d "$connection" \\
  < "$d/read.sql" > "$d/stdout" 2> "$d/stderr" || psql_status=$?
if [ "$psql_status" -ne 0 ]; then
  : > "$d/stdout" || exit 1
fi`;
}
