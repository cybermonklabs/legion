import { CONTROL_ROW, CopyButton, CopyWordsButton } from "@legion/design/ui";

export const title = "Copy buttons";

const LONG = "legion-workspace-for-the-nightly-release-pipeline-and-its-reviewers:12.3";

export function Page() {
  return (
    <div className="grid gap-4">
      <h1 className="text-xl font-semibold">{title}</h1>
      <div className="grid w-64 gap-1">
        <div className={CONTROL_ROW}>
          <CopyButton label="Copy reference CORE-42" text="CORE-42" />
          <CopyWordsButton
            label="Copy session ID planner-0001"
            text="planner-0001"
            words="Session ID"
          />
        </div>
        <div data-testid="narrow">
          <CopyWordsButton label={`Copy tmux target ${LONG}`} text={LONG} words={LONG} />
        </div>
      </div>
    </div>
  );
}
