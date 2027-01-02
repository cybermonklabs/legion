import {
  AlertDialog,
  AlertDialogPopup,
  AlertDialogTrigger,
  Button,
  Dialog,
  DialogClose,
  DialogDescription,
  DialogPopup,
  DialogTitle,
  DialogTrigger,
  innermostModal,
  Listbox,
  ListboxAction,
  ListboxFoot,
  ListboxHead,
  ListboxNote,
  ListboxOption,
  ListboxSearch,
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
  useListbox,
} from "@legion/design/ui";
import { useEffect, useRef, useState } from "react";

export const title = "Popups";

const PRIORITIES = ["Low", "Normal", "Urgent"] as const;
const LABELS = ["Red", "Green", "Lime"];
const PLAN = "Version 2 - the plan after the second review";

const itself = (label: string) => label;
const fold = (words: string) => words.trim().toLowerCase();

function LabelRows() {
  const [selected, setSelected] = useState<readonly string[]>([]);
  const toggle = (label: string) =>
    setSelected((was) =>
      was.includes(label) ? was.filter((other) => other !== label) : [...was, label]
    );
  const list = useListbox({ labelOf: itself, normalize: fold, onPick: toggle, options: LABELS });
  return (
    <>
      <ListboxHead htmlFor="label-search">
        <ListboxSearch
          aria-activedescendant={list.active === undefined ? undefined : `label-${list.active}`}
          aria-controls="label-rows"
          aria-label="Search labels"
          id="label-search"
          onChange={(event) => list.search(event.target.value)}
          onKeyDown={(event) => list.keys(event)}
          placeholder="Search labels"
          value={list.query}
        />
      </ListboxHead>
      <Listbox aria-label="Labels" id="label-rows" multiple>
        {list.visible.map((label) => (
          <ListboxOption
            active={label === list.active}
            id={`label-${label}`}
            key={label}
            mark="box"
            onClick={() => toggle(label)}
            selected={selected.includes(label)}
            tabIndex={-1}
          >
            {label}
          </ListboxOption>
        ))}
      </Listbox>
      {list.visible.length > 0 ? null : <ListboxNote>No matching labels</ListboxNote>}
      <ListboxFoot>
        <ListboxAction afterMark onClick={() => setSelected([])}>
          Clear labels
        </ListboxAction>
      </ListboxFoot>
    </>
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
      <Popover>
        <PopoverTrigger aria-haspopup="listbox">Labels</PopoverTrigger>
        <PopoverPopup align="start" aria-label="Labels" className="w-48">
          <LabelRows />
        </PopoverPopup>
      </Popover>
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
