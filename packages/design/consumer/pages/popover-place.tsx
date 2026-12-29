import { Button, Popover, PopoverPopup, PopoverTrigger } from "@legion/design/ui";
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
      <section aria-label="Box" className="h-64 w-full overflow-y-auto border border-border">
        <div className="h-40" />
        <Anchored />
        <div className="h-[200vh]" />
      </section>
      <div className="h-[200vh]" />
    </div>
  );
}
