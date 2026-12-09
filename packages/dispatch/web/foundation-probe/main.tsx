import { type ReactNode, useRef, useState } from "react";
import { createRoot } from "react-dom/client";
import { FoundationDialog } from "../src/components/foundation/dialog";
import { FoundationDisplayMenu } from "../src/components/foundation/display-menu";
import { FoundationMultiSelect } from "../src/components/foundation/multi-select";
import { FoundationPopover } from "../src/components/foundation/popover";
import { FoundationRoot } from "../src/components/foundation/root";
import { FoundationSelect } from "../src/components/foundation/select";
import { FoundationTooltip } from "../src/components/foundation/tooltip";
import { PanelTrigger } from "../src/components/PanelTrigger";
import { SplitButton } from "../src/components/SplitButton";
import "../src/styles.css";

const params = new URLSearchParams(location.search);
const control = params.get("control") ?? "display-menu";

/** Fixed-data counterparts of the same wrappers used by the real pages. Each visit renders one
 * control, so the browser driver can attribute its popup and focus without library-specific DOM. */
function Probe(): ReactNode {
  const [open, setOpen] = useState(false);
  const [outerOpen, setOuterOpen] = useState(false);
  const [picked, setPicked] = useState("1");
  const [selected, setSelected] = useState<string[]>([]);
  const note = useRef<HTMLTextAreaElement>(null);
  let target: ReactNode;
  const picker = (
    <FoundationMultiSelect
      emptyMessage="No matching project."
      label="Project"
      onChange={setSelected}
      onOpenChange={setOpen}
      open={open}
      options={["ACME", "DEMO", "EXAMPLE"]}
      searchLabel="Search projects"
      selected={selected}
      triggerAriaLabel="Filter by project"
    />
  );
  switch (control) {
    case "display-menu":
      target = <FoundationDisplayMenu label="View" onOpenChange={setOpen} open={open} sections={[
        { id: "sort", label: "Sort by", value: picked, onChange: setPicked, options: [
          { value: "1", label: "Priority" }, { value: "newest", label: "Newest first" },
        ] },
        { id: "group", label: "Group by", value: "none", onChange: setPicked, options: [
          { value: "none", label: "None" }, { value: "project", label: "Project" },
        ] },
      ]} />;
      break;
    case "action-menu":
      target = <form onSubmit={(event) => event.preventDefault()}><SplitButton
        action="Answer" menuOpen={open} onMenuOpenChange={setOpen}
        groups={[
          [{ id: "rewrite", label: "Rewrite", hotkey: "r", run: () => setPicked("rewrite") },
            { id: "ask-back", label: "Ask back", hotkey: "b", run: () => setPicked("ask-back") }],
          [{ id: "decline", label: "Decline to answer", hotkey: "n", run: () => setPicked("decline") }],
        ]}
      /></form>;
      break;
    case "popover":
      target = <FoundationPopover onOpenChange={setOpen} open={open} panelClassName="w-64 rounded border bg-white p-3" panelLabel="Recipients" trigger="Reaches 2" triggerClassName="rounded border p-2">
        <h2>Reaches 2</h2><button type="button" onClick={() => setPicked("unfollow")}>Unfollow</button>
        <button type="button" onClick={() => setOpen(false)}>Close</button>
      </FoundationPopover>;
      break;
    case "dialog":
      target = <><button type="button" onClick={() => setOpen(true)}>Decline to answer</button>{open ? <FoundationDialog
        backdropClassName="bg-black/40" initialFocusRef={note} label="Decline to answer" onClose={() => setOpen(false)} panelClassName="w-full max-w-sm rounded border bg-white p-4"
      ><h2>Decline to answer</h2><label>Note (optional)<textarea aria-label="Note (optional)" ref={note} /></label>
        <button type="button" onClick={() => setOpen(false)}>Cancel</button>
        <button type="button" onClick={() => { setPicked("declined"); setOpen(false); }}>Decline to answer</button>
      </FoundationDialog> : null}</>;
      break;
    case "select":
      target = <FoundationSelect children={picked === "" ? "Priority" : `P${picked}`} emptyMessage="No priority matches that." label="Priority of ACME-1" onOpenChange={setOpen} onPick={setPicked} open={open} optionLabel={(value) => value === "" ? "Unset" : `P${value}`} options={["", "0", "1", "2", "3"]} searchLabel="Search priorities" triggerClassName="rounded border p-2" value={picked} />;
      break;
    case "multi-select":
      target = picker;
      break;
    case "nested-multi-select":
      target = <PanelTrigger label="Filter" open={outerOpen} onOpenChange={setOuterOpen}>{() => picker}</PanelTrigger>;
      break;
    case "tooltip":
      target = <FoundationTooltip label="Copy session ID"><button type="button" onClick={() => setPicked("copied")}>Copy ID</button></FoundationTooltip>;
      break;
    default:
      throw new Error(`Unknown probe control: ${control}`);
  }
  return <><button type="button" data-before="">Before</button><div data-probe-target="" style={params.has("edge") ? { position: "fixed", right: 8, bottom: 8 } : { margin: 40, display: "inline-block" }}>{target}</div><button type="button" data-after="">After</button><output data-state="">{JSON.stringify({ picked, selected, open, outerOpen })}</output></>;
}

createRoot(document.getElementById("root")!).render(<FoundationRoot><Probe /></FoundationRoot>);
