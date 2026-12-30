export function clickhouseUrl(file: string): string | undefined {
  const url = process.env.ACTIVITY_TEST_CLICKHOUSE_URL;
  if (url) return url;
  if (process.env.TEST_SRCDIR || process.env.GITHUB_ACTIONS === "true")
    throw new Error(
      `${file}: ACTIVITY_TEST_CLICKHOUSE_URL is not set. Under Bazel and on GitHub Actions these tests must run against ClickHouse, not skip: run them as //packages/activity:bun_test_clickhouse, whose ClickHouse service gives the URL.`
    );
  console.warn(
    `${file}: the ClickHouse tests are skipped; set ACTIVITY_TEST_CLICKHOUSE_URL to a ClickHouse HTTP URL, such as http://127.0.0.1:8123/, to run them.`
  );
  return undefined;
}
