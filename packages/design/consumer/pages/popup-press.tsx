import {
  Button,
  Combobox,
  ComboboxEmpty,
  ComboboxInput,
  ComboboxItem,
  ComboboxList,
  ComboboxPopup,
  Dialog,
  DialogClose,
  DialogPopup,
  DialogTitle,
  DialogTrigger,
  Field,
  Icon,
  Input,
  Menu,
  MenuItem,
  MenuPopup,
  MenuTrigger,
  Popover,
  PopoverClose,
  PopoverPopup,
  PopoverTrigger,
  Select,
  SelectItem,
  SelectPopup,
  SelectTrigger,
  SelectValue,
} from "@legion/design/ui";

export const title = "Popup presses";

const PRIORITIES = ["Low", "Normal", "Urgent"] as const;
const ASSIGNEES = ["Ari", "Jo"];

export function Page() {
  return (
    <div className="flex max-w-md flex-col items-start gap-6 text-sm">
      <h1 className="text-xl font-semibold">{title}</h1>
      <div className="flex w-full flex-wrap items-end gap-3">
        <Field label="Notes">
          <Input />
        </Field>
        <Button>Page target</Button>
      </div>
      <p>Plain words beside the popups.</p>
      <Menu>
        <MenuTrigger>Actions</MenuTrigger>
        <MenuPopup aria-label="Actions" align="start">
          <MenuItem>Assign</MenuItem>
          <MenuItem>Snooze</MenuItem>
        </MenuPopup>
      </Menu>
      <Popover>
        <PopoverTrigger>Open popover</PopoverTrigger>
        <PopoverPopup aria-label="Popover example" align="start">
          <PopoverClose>Close popover</PopoverClose>
        </PopoverPopup>
      </Popover>
      <Select<string> defaultValue="Normal">
        <SelectTrigger aria-label="Priority" sizing="content">
          <SelectValue />
          <Icon name="chevron-down" />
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
        <Combobox<string> items={ASSIGNEES} openOnInputClick>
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
      <Dialog>
        <DialogTrigger>Open dialog</DialogTrigger>
        <DialogPopup className="flex flex-col items-start gap-3">
          <DialogTitle>Preferences</DialogTitle>
          <DialogClose>Close preferences</DialogClose>
        </DialogPopup>
      </Dialog>
      <Menu>
        <MenuTrigger keepSelection>Format</MenuTrigger>
        <MenuPopup aria-label="Format" align="start">
          <MenuItem>Bold</MenuItem>
          <MenuItem>Italic</MenuItem>
        </MenuPopup>
      </Menu>
      <Popover tabLeavesTo="trigger">
        <PopoverTrigger>Open filters</PopoverTrigger>
        <PopoverPopup aria-label="Filters" align="start" className="flex gap-2">
          <Button>Project</Button>
          <Button>Status</Button>
        </PopoverPopup>
      </Popover>
      <Button>After the filters</Button>
    </div>
  );
}
