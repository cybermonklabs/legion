import { Checkbox, Radio, RadioGroup, Switch } from "@legion/design/ui";
import { useState } from "react";

export const title = "Held choices";

export function Page() {
  const [presses, setPresses] = useState(0);
  const [changes, setChanges] = useState(0);
  const [sent, setSent] = useState(0);
  const press = () => setPresses((count) => count + 1);
  const change = () => setChanges((count) => count + 1);
  return (
    <div className="flex max-w-md flex-col gap-6 text-sm">
      <h1 className="text-xl font-semibold">{title}</h1>
      <form
        className="flex flex-col items-start gap-4"
        onSubmit={(event) => {
          event.preventDefault();
          setSent((count) => count + 1);
        }}
      >
        <RadioGroup label="Expires" onValueChange={change} readOnly value="week">
          <Radio aria-disabled label="In a week" onClick={press} value="week" />
          <Radio aria-disabled label="In a month" onClick={press} value="month" />
        </RadioGroup>
        <Checkbox aria-disabled label="Read issues" onCheckedChange={change} onClick={press} />
        <Checkbox label="Write issues" onCheckedChange={change} onClick={press} readOnly />
        <Switch aria-disabled label="Live" onCheckedChange={change} onClick={press} />
        <Checkbox label="Free" onCheckedChange={change} onClick={press} />
        <RadioGroup defaultValue="year" disabled label="Kept">
          <Radio label="For a year" value="year" />
        </RadioGroup>
        <Checkbox disabled label="Archive" />
        <Switch disabled label="Paused" />
        <button className="hidden" type="submit">
          Send
        </button>
      </form>
      <p role="status">
        Presses: {presses}. Changes: {changes}. Sent: {sent}.
      </p>
    </div>
  );
}
