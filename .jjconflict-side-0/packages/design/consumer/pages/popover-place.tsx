import {
  Button,
  Dialog,
  DialogPopup,
  DialogTitle,
  DialogTrigger,
  Menu,
  MenuItem,
  MenuPopup,
  MenuTrigger,
  Popover,
  PopoverPopup,
  PopoverTrigger,
  PreviewCard,
} from "@legion/design/ui";
import { useRef, useState } from "react";

export const title = "Popover place";

const CHOICES = Array.from({ length: 8 }, (_, index) => `Choice ${index + 1}`);

function Choices() {
  return (
    <>
      {CHOICES.map((choice) => (
        <Button key={choice}>{choice}</Button>
      ))}
      <div className="sticky bottom-0 bg-surface">
        <Button>Apply</Button>
      </div>
    </>
  );
}

function Anchored() {
  const anchor = useRef<HTMLButtonElement>(null);
  const [open, setOpen] = useState(false);
  return (
    <>
      <Button aria-expanded={open} onClick={() => setOpen(!open)} ref={anchor}>
        Anchored
      </Button>
      <Popover open={open} onOpenChange={setOpen}>
        <PopoverPopup aria-label="Anchored panel" align="start" anchor={anchor} staysInWindow>
          <Button>First</Button>
        </PopoverPopup>
      </Popover>
    </>
  );
}

function AnchoredMenu() {
  const anchor = useRef<HTMLButtonElement>(null);
  const [open, setOpen] = useState(false);
  return (
    <div>
      <Button aria-expanded={open} onClick={() => setOpen(!open)} ref={anchor}>
        Anchored menu
      </Button>
      <Menu open={open} onOpenChange={setOpen}>
        <MenuPopup aria-label="Anchored menu" align="start" anchor={anchor} staysInWindow>
          <MenuItem>Pin</MenuItem>
          <MenuItem>Mute</MenuItem>
        </MenuPopup>
      </Menu>
    </div>
  );
}

const ITEMS = Array.from({ length: 30 }, (_, index) => `Item ${index + 1}`);

function LongMenu() {
  return (
    <Menu>
      <MenuTrigger>Long menu</MenuTrigger>
      <MenuPopup align="start" aria-label="Long menu">
        {ITEMS.map((item) => (
          <MenuItem key={item}>{item}</MenuItem>
        ))}
      </MenuPopup>
    </Menu>
  );
}

function Usage() {
  const anchor = useRef<HTMLButtonElement>(null);
  const [open, setOpen] = useState(false);
  return (
    <span>
      <Button aria-expanded={open} onClick={() => setOpen(!open)} ref={anchor}>
        Usage
      </Button>
      <Popover open={open} onOpenChange={setOpen}>
        <PopoverPopup aria-label="Usage panel" align="start" anchor={anchor} keepFocus>
          Half of the window is in use.
        </PopoverPopup>
      </Popover>
    </span>
  );
}

function Marked() {
  const mark = useRef<HTMLSpanElement>(null);
  const [open, setOpen] = useState(false);
  return (
    <span>
      <Button aria-expanded={open} onClick={() => setOpen(!open)}>
        Marked
      </Button>
      <span className="inline-block size-0" ref={mark} />
      <Popover open={open} onOpenChange={setOpen}>
        <PopoverPopup aria-label="Marked panel" align="start" anchor={mark}>
          <Button>At the mark</Button>
        </PopoverPopup>
      </Popover>
    </span>
  );
}

function Previewed() {
  const words = useRef<HTMLButtonElement>(null);
  const [shown, setShown] = useState(false);
  return (
    <span className="flex gap-2">
      <Button onClick={() => setShown(!shown)} ref={words}>
        Previewed
      </Button>
      <Button>After the words</Button>
      {shown ? (
        <PreviewCard anchor={words} aria-label="Previewed panel" role="dialog">
          <p>What the words mean.</p>
          <Button>In the card</Button>
        </PreviewCard>
      ) : null}
    </span>
  );
}

function Filters() {
  return (
    <Popover tabLeavesTo="trigger">
      <PopoverTrigger>Filters</PopoverTrigger>
      <PopoverPopup aria-label="Filters panel" align="start" className="flex gap-2">
        <Button>Project</Button>
        <Popover>
          <PopoverTrigger>Status</PopoverTrigger>
          <PopoverPopup aria-label="Status panel" align="start" keepFocus>
            Two are open.
          </PopoverPopup>
        </Popover>
        <Dialog>
          <DialogTrigger render={<Button>Rename</Button>} />
          <DialogPopup>
            <DialogTitle>Rename the filter</DialogTitle>
            <Button>Keep</Button>
            <Button>Save</Button>
          </DialogPopup>
        </Dialog>
      </PopoverPopup>
    </Popover>
  );
}

export function Page() {
  return (
    <div className="flex max-w-md flex-col items-start gap-6 text-sm">
      <h1 className="text-xl font-semibold">{title}</h1>
      <Popover>
        <PopoverTrigger>Triggered</PopoverTrigger>
        <PopoverPopup
          aria-label="Triggered panel"
          align="start"
          className="flex max-h-40 flex-col items-start gap-2"
        >
          <Choices />
        </PopoverPopup>
      </Popover>
      <Popover>
        <PopoverTrigger>Usual</PopoverTrigger>
        <PopoverPopup
          aria-label="Usual panel"
          align="start"
          className="flex flex-col items-start gap-2"
        >
          <Choices />
        </PopoverPopup>
      </Popover>
      <Usage />
      <Button>After the usage</Button>
      <Marked />
      <Previewed />
      <Filters />
      <div className="flex gap-2">
        <Button>After the filters</Button>
        <LongMenu />
      </div>
      <section aria-label="Box" className="h-64 w-full overflow-y-auto border border-border">
        <div className="h-40" />
        <Anchored />
        <AnchoredMenu />
        <div className="h-[200vh]" />
      </section>
      <div className="h-[200vh]" />
    </div>
  );
}
