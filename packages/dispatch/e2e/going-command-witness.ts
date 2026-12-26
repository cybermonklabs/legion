import { createIssue, createProject } from "./api";

const sailingLimit = "1.8 metres";
const spec = `# Ferry launch

The harbour entrance must stay clear.

## Crew handoff

The duty mate signs the paper roster.

## Departure check

Check the tide board at the west gate.

## Passenger notice

Print the sailing card on yellow paper.
`;

// E8 browser acceptance input. Seed in the real-stack test's disposable database, then enter
// these words in the real panel once the typed workflow and plan UI are mounted. The strings
// describe a person's requests and independently expected evidence, not model responses.
export async function seedGoingCommandWitness() {
  const project = "FERRY";
  await createProject({ key: project, name: "Ferry service" });
  const parent = await createIssue({ project, spec, title: "Prepare the ferry launch" });
  const dock = await createIssue({ parent: parent.key, project, title: "Check the dock gate" });
  const crew = await createIssue({ parent: parent.key, project, title: "Print the crew roster" });
  const tide = await createIssue({
    project,
    spec: `# Harbour clearance\n\nThe minimum sailing depth is ${sailingLimit}.\n`,
    title: "Record the harbour sailing limit",
  });
  return {
    answer: {
      prompt: `What minimum sailing depth does the spec of ${tide.key} record? Cite that issue or its spec.`,
      sourceIssue: tide.key,
      sourceDocument: `dispatch://${tide.key}/spec`,
      expectedFact: sailingLimit,
    },
    fields: {
      prompt: `Set ${dock.key} to P1 and assign it to me.`,
      issue: dock.key,
      priority: 1,
      assignee: "alice",
    },
    split: {
      prompt: `Split ${parent.key}: create Dock readiness and Crew readiness as children. Move ${dock.key} under Dock readiness and ${crew.key} under Crew readiness.`,
      originalParent: parent.key,
      moves: [
        { child: dock.key, newParentTitle: "Dock readiness" },
        { child: crew.key, newParentTitle: "Crew readiness" },
      ],
    },
    document: {
      issue: parent.key,
      source: `dispatch://${parent.key}/spec`,
      original: spec,
      prompt: `Suggest changes to the spec of ${parent.key}: move the Departure check section before Crew handoff; in Departure check replace the tide-board instruction with "Check the digital tide reading at the west gate." In Crew handoff replace the roster instruction with "The duty mate signs the electronic roster." Leave Passenger notice alone.`,
      revision:
        'Keep the section move and crew edit, but say "Check the digital tide reading at the east gate."',
      revisedHeadings: ["Departure check", "Crew handoff", "Passenger notice"],
      revisedParagraphs: [
        "Check the digital tide reading at the east gate.",
        "The duty mate signs the electronic roster.",
      ],
      unchangedParagraph: "Print the sailing card on yellow paper.",
    },
  };
}
