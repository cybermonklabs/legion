import {
  AlertDialog,
  AlertDialogPopup,
  AlertDialogTrigger,
  Button,
  Combobox,
  ComboboxChip,
  ComboboxChipRemove,
  ComboboxChips,
  ComboboxClear,
  ComboboxEmpty,
  ComboboxInput,
  ComboboxItem,
  ComboboxList,
  ComboboxPopup,
  Dialog,
  DialogClose,
  DialogDescription,
  DialogPopup,
  DialogTitle,
  DialogTrigger,
  innermostModal,
  Menu,
  MenuItem,
  MenuPopup,
  MenuTrigger,
  PickerTrigger,
  Popover,
  PopoverClose,
  PopoverPopup,
  PopoverTrigger,
  Select,
  SelectItem,
  SelectPopup,
  SelectTrigger,
  SelectValue,
  Tab,
  TabList,
  TabPanel,
  Tabs,
  Tooltip,
} from "@legion/design/ui";
import { useEffect, useRef, useState } from "react";

export const title = "Popups";

const PRIORITIES = ["Low", "Normal", "Urgent"] as const;
const LABELS = ["Red", "Green", "Lime"];
const REFRESHED_LABELS = ["Green", "Red", "Brick red", "Lime"];
const ASSIGNEES = ["Ari", "Jo"];
const PLAN = "Version 2 - the plan after the second review";

function LabelPicker() {
  const [labels, setLabels] = useState(LABELS);
  const [selected, setSelected] = useState<string[]>([]);
  return (
    <Combobox<string, true>
      multiple
      openOnInputClick
      items={labels}
      value={selected}
      onValueChange={setSelected}
    >
      <ComboboxChips aria-label={selected.length === 0 ? undefined : "Selected labels"}>
        {selected.map((label) => (
          <ComboboxChip key={label}>
            {label}
            <ComboboxChipRemove aria-label={`Remove ${label}`}>×</ComboboxChipRemove>
          </ComboboxChip>
        ))}
        <ComboboxInput aria-label="Search labels" placeholder="Search labels" />
      </ComboboxChips>
      <ComboboxPopup align="start" className="w-(--anchor-width)">
        <ComboboxEmpty>No matching labels</ComboboxEmpty>
        <ComboboxList aria-label="Labels">
          {(label: string) => (
            <ComboboxItem key={label} value={label}>
              {label}
            </ComboboxItem>
          )}
        </ComboboxList>
        <div className="flex flex-wrap items-center gap-2 p-1">
          <Button
            variant="ghost"
            onMouseDown={(event) => event.preventDefault()}
            onClick={() => setLabels(REFRESHED_LABELS)}
          >
            Refresh results
          </Button>
          <ComboboxClear>Clear filter</ComboboxClear>
        </div>
      </ComboboxPopup>
    </Combobox>
  );
}

function Preferences() {
  return (
    <Dialog>
      <DialogTrigger>Open dialog</DialogTrigger>
      <DialogPopup className="flex flex-col items-start gap-3">
        <DialogTitle>Preferences</DialogTitle>
        <DialogDescription>Choose which information to show next to a project.</DialogDescription>
        <Popover>
          <PopoverTrigger>More details</PopoverTrigger>
          <PopoverPopup aria-label="Preference details" align="start">
            <PopoverClose>Done</PopoverClose>
          </PopoverPopup>
        </Popover>
        <p className="text-sm">
          When project labels change, refresh the results to see new labels.
        </p>
        <Tooltip label="Refresh shows the latest project labels">
          <Button>Label help</Button>
        </Tooltip>
        <DialogClose>Close preferences</DialogClose>
      </DialogPopup>
    </Dialog>
  );
}

function Removal() {
  const cancel = useRef<HTMLButtonElement>(null);
  const [removed, setRemoved] = useState(false);
  return (
    <AlertDialog>
      <AlertDialogTrigger>Remove project</AlertDialogTrigger>
      <output data-testid="project-state">{removed ? "Project removed" : "Project kept"}</output>
      <AlertDialogPopup cancelRef={cancel} className="flex flex-col gap-3">
        <DialogTitle>Remove project?</DialogTitle>
        <DialogDescription>This permanently removes the project.</DialogDescription>
        <div className="flex flex-wrap justify-end gap-2">
          <DialogClose onClick={() => setRemoved(true)}>Remove permanently</DialogClose>
          <DialogClose ref={cancel}>Cancel</DialogClose>
        </div>
      </AlertDialogPopup>
    </AlertDialog>
  );
}

function ChangingRows() {
  const [rows, setRows] = useState(["Read", "Mute", "Last"]);
  useEffect(() => {
    const change = (event: Event) => {
      if (event instanceof CustomEvent) setRows(event.detail);
    };
    window.addEventListener("menu-rows", change);
    return () => window.removeEventListener("menu-rows", change);
  }, []);
  return (
    <Menu>
      <MenuTrigger>Rows</MenuTrigger>
      <MenuPopup aria-label="Rows" align="start">
        {rows.map((row) => (
          <MenuItem key={row}>{row}</MenuItem>
        ))}
      </MenuPopup>
    </Menu>
  );
}

export function Page() {
  const [pageKeys, setPageKeys] = useState(0);
  const [action, setAction] = useState("None");
  useEffect(() => {
    const shortcut = (event: KeyboardEvent) => {
      if (event.key === "j" && innermostModal() === null) setPageKeys((count) => count + 1);
    };
    document.addEventListener("keydown", shortcut);
    return () => document.removeEventListener("keydown", shortcut);
  }, []);
  return (
    <div className="flex max-w-md flex-col items-start gap-6 text-sm">
      <h1 className="text-xl font-semibold">{title}</h1>
      <div className="flex flex-wrap items-center gap-2">
        <Menu>
          <MenuTrigger>Actions</MenuTrigger>
          <MenuPopup aria-label="Actions" align="start">
            <MenuItem onClick={() => setAction("Assign")}>Assign</MenuItem>
            <MenuItem onClick={() => setAction("Close issue")}>Close issue</MenuItem>
            <MenuItem onClick={() => setAction("Snooze")}>Snooze</MenuItem>
          </MenuPopup>
        </Menu>
        <output aria-label="Last action">{action}</output>
      </div>
      <div className="flex flex-wrap items-center gap-2">
        <Button>Page target</Button>
        <Tooltip label="Preferences apply to this project">
          <Button>Project help</Button>
        </Tooltip>
        <output aria-label="Page shortcuts" data-testid="page-shortcuts">
          {pageKeys}
        </output>
      </div>
      <Select<string> defaultValue="Normal">
        <SelectTrigger aria-label="Priority" sizing="content">
          <SelectValue />
        </SelectTrigger>
        <SelectPopup aria-label="Priorities" align="start">
          {PRIORITIES.map((priority) => (
            <SelectItem key={priority} value={priority}>
              {priority}
            </SelectItem>
          ))}
        </SelectPopup>
      </Select>
      <div className="w-full max-w-xs">
        <LabelPicker />
        <Combobox<string> items={ASSIGNEES}>
          <ComboboxInput aria-label="Search assignee" placeholder="Search assignee" />
          <ComboboxPopup align="start" className="w-(--anchor-width)">
            <ComboboxEmpty>No matching assignees</ComboboxEmpty>
            <ComboboxList aria-label="Assignees">
              {(assignee: string) => (
                <ComboboxItem key={assignee} value={assignee}>
                  {assignee}
                </ComboboxItem>
              )}
            </ComboboxList>
          </ComboboxPopup>
        </Combobox>
      </div>
      <Popover>
        <PopoverTrigger>Open popover</PopoverTrigger>
        <PopoverPopup aria-label="Popover example" align="start">
          <PopoverClose>Close popover</PopoverClose>
        </PopoverPopup>
      </Popover>
      <div className="flex flex-wrap items-center gap-2 md:any-pointer-coarse:gap-4">
        <Preferences />
        <Removal />
      </div>
      <Tabs defaultValue="overview">
        <TabList aria-label="Sections">
          <Tab value="overview">Overview</Tab>
          <Tab value="notes">Notes</Tab>
        </TabList>
        <TabPanel id="example-overview" tabIndex={0} value="overview">
          Project overview
        </TabPanel>
        <TabPanel id="example-notes" tabIndex={0} value="notes">
          Notes for the next review
        </TabPanel>
      </Tabs>
      <ChangingRows />
      <div className="w-48">
        <Popover>
          <PopoverTrigger
            render={
              <PickerTrigger aria-label={`Plan: ${PLAN}`} wordsTitle={PLAN}>
                {PLAN}
              </PickerTrigger>
            }
          />
          <PopoverPopup aria-label="Plans" align="start">
            <PopoverClose>Close plans</PopoverClose>
          </PopoverPopup>
        </Popover>
      </div>
      <div>
        <PickerTrigger look="head">Snooze</PickerTrigger>
      </div>
    </div>
  );
}
