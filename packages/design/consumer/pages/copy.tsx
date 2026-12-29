import { CONTROL_ROW, CopyButton } from "@legion/design/ui";

export const title = "Copy buttons";

const LONG = "legion-workspace-for-the-nightly-release-pipeline-and-its-reviewers:12.3";

export function Page() {
  return (
    <div className="grid gap-4">
      <h1 className="text-xl font-semibold">{title}</h1>
      <div className={CONTROL_ROW}>
        <CopyButton label="Copy reference CORE-42" text="CORE-42" />
        <CopyButton
          label="Copy session ID planner-0001"
          text="planner-0001"
          words={{ text: "Session ID" }}
        />
      </div>
      <div className="w-64" data-testid="narrow">
        <CopyButton label={`Copy tmux target ${LONG}`} text={LONG} words={{ text: LONG }} />
      </div>
    </div>
  );
}
