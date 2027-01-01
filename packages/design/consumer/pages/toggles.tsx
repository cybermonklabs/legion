import { CONTROL_ROW, ToggleIconButton } from "@legion/design/ui";
import { useState } from "react";

export const title = "Icon toggles";

const LOOKS = [
  { name: "standard", quiet: false },
  { name: "quiet", quiet: true },
] as const;

export function Page() {
  const [pinned, setPinned] = useState<readonly string[]>([]);
  const toggle = (name: string) =>
    setPinned((names) =>
      names.includes(name) ? names.filter((one) => one !== name) : [...names, name]
    );
  return (
    <div className="flex flex-col gap-6">
      <h1 className="text-xl font-semibold">Icon toggles</h1>
      <p role="status">Pinned: {pinned.join(", ")}</p>
      {LOOKS.map(({ name, quiet }) => (
        <section aria-label={name} className="flex flex-col gap-4" key={name}>
          <h2 className="font-semibold">{name}</h2>
          <div className={CONTROL_ROW}>
            <ToggleIconButton
              icon="pin"
              label={pinned.includes(name) ? "Unpin" : "Pin"}
              onClick={() => toggle(name)}
              pressed={pinned.includes(name)}
              quiet={quiet}
            />
            <ToggleIconButton icon="pin" label="Unpin another" pressed quiet={quiet} />
            <ToggleIconButton
              aria-disabled
              icon="pin"
              label="Pin, held"
              pressed={false}
              quiet={quiet}
            />
            <ToggleIconButton aria-disabled icon="pin" label="Unpin, held" pressed quiet={quiet} />
          </div>
        </section>
      ))}
    </div>
  );
}
