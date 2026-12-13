/** @stack real the original authored member trees saved by each build's live editor through each build's server. */
import { splitContext } from "./cross-build-context";
import { runR9MemberMatrix } from "./cross-build-r9";
import { dispatchProcesses } from "./harness-processes";
import { test } from "./test";

test.use({ trace: "off" });

for (const pageProcess of dispatchProcesses) {
  for (const server of dispatchProcesses) {
    // SLOW(>=2s): every original member is saved and reloaded on both editing surfaces.
    test(`R9 member saves: ${pageProcess}/${server}`, async ({ browser }) => {
      test.setTimeout(2_700_000);
      const started = Date.now();
      const context = await splitContext(browser, pageProcess, server);
      try {
        await runR9MemberMatrix(context, server, `${pageProcess}/${server}`);
      } finally {
        console.log(
          `R9-CELL-TIME cell=${pageProcess}/${server} elapsed_ms=${Date.now() - started}`
        );
        await context.close();
      }
    });
  }
}
