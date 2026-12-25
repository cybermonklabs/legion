import {
  type ExportFence,
  readExportFence,
  requireEvidence,
  type Scenario,
  sqlFor,
  UnknownEvidence,
} from "./production-read-evidence";

const artifactId = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/u;
const fenceColumn = { before: "safe_delete_before", after: "safe_delete_after" } as const;
const footer = Buffer.from("\n(1 row)\n");

export const exportPsqlArgs = [
  "-X",
  "-q",
  "-w",
  "-v",
  "ON_ERROR_STOP=1",
  "--single-transaction",
  "-c",
  "SET TRANSACTION ISOLATION LEVEL READ COMMITTED READ ONLY",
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

export function fenceQuery(scenario: Scenario, position: keyof ExportFence) {
  const [first, second] = scenario.documents.map((doc) => doc.artifactId);
  requireEvidence(
    first && second && artifactId.test(first) && artifactId.test(second) && first !== second,
    "the export fence requires two distinct canonical artifact IDs"
  );
  return `select json_object_agg(requested.id::text, bounds.update_range) as ${fenceColumn[position]}
from (values ('${first}'::uuid), ('${second}'::uuid)) as requested(id)
cross join lateral (
  select case when min(version) is not null
    then json_build_object('first', min(version)::text, 'last', max(version)::text)
  end as update_range
  from doc_updates where artifact_id = requested.id
) as bounds;\n`;
}

export function psqlEnvelope(scenario: Scenario, sql: string) {
  requireEvidence(sql === sqlFor(scenario), "the SQL file differs from the approved query");
  return fenceQuery(scenario, "before") + sql + fenceQuery(scenario, "after");
}

function readFenceRow(stdout: Buffer, start: number, position: keyof ExportFence) {
  const header = Buffer.from(`${fenceColumn[position]}\n`);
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
  const end = stdout.indexOf(`\n${fenceColumn.after}\n`, before.next) + 1;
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

export function controllerReadRecipe(scenario: Scenario, sqlSha256: string) {
  requireEvidence(/^[0-9a-f]{64}$/u.test(sqlSha256), "the export SQL has no verified digest");
  const flags = exportPsqlArgs
    .map((arg) => (arg === "\t" ? "$'\\t'" : arg.includes(" ") ? `'${arg}'` : arg))
    .join(" ");
  return `cp -- "$read_sql" "$d/read.sql" || exit 1
printf '%s  %s\\n' '${sqlSha256}' "$d/read.sql" | sha256sum --check --status || exit 1
{ cat <<'SAFE_DELETE_BEFORE' && cat -- "$d/read.sql" && cat <<'SAFE_DELETE_AFTER'
${fenceQuery(scenario, "before")}SAFE_DELETE_BEFORE
${fenceQuery(scenario, "after")}SAFE_DELETE_AFTER
} > "$d/export.sql" || exit 1

export LC_ALL=C
psql_status=0
PGPASSFILE="$d/pgpass" psql ${flags} -d "$connection" \\
  < "$d/export.sql" > "$d/framed" 2> "$d/stderr" || psql_status=$?

split_export() {
  local before_label before_json before_footer after_label after_json after_footer skip count total
  {
    IFS= read -r before_label &&
    IFS= read -r before_json &&
    IFS= read -r before_footer
  } < "$d/framed" || return 1
  {
    IFS= read -r after_label &&
    IFS= read -r after_json &&
    IFS= read -r after_footer
  } < <(tail -n 3 -- "$d/framed") || return 1
  [ "$before_label" = '${fenceColumn.before}' ] && [ "$after_label" = '${fenceColumn.after}' ] &&
    [ "$before_footer" = '(1 row)' ] && [ "$after_footer" = '(1 row)' ] || return 1
  skip=$((\${#before_label} + \${#before_json} + \${#before_footer} + 3))
  total=$(wc -c < "$d/framed") || return 1
  count=$((total - skip - \${#after_label} - \${#after_json} - \${#after_footer} - 3))
  [ "$count" -gt 0 ] || return 1
  jq -cn --argjson before "$before_json" --argjson after "$after_json" \\
    '{before: $before, after: $after}' > "$d/fence.json" || return 1
  dd if="$d/framed" of="$d/stdout" iflag=skip_bytes,count_bytes \\
    skip="$skip" count="$count" status=none
}
if [ "$psql_status" -ne 0 ] || ! split_export; then
  : > "$d/stdout" && printf '%s\\n' null > "$d/fence.json" || exit 1
fi`;
}
