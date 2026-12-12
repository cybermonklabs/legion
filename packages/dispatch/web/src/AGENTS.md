`packages/dispatch/ARCHITECTURE.md`, "Modules", holds the modules that the code under this directory goes through; the layout rules of its pages follow here.

## Layout

The layout rule and its six points are in `packages/design/AGENTS.md` ("Layout").

`bun run e2e:layout`, from `packages/dispatch`, runs Dispatch's four layout specs in `packages/dispatch/e2e/`, which import the package's layout instruments (`@legion/design/layout/*`): `layout-measure.stub.e2e.ts`, `layout-rule.stub.e2e.ts`, `issue-header-layout.stub.e2e.ts` and `inbox-approval-layout.stub.e2e.ts`.
