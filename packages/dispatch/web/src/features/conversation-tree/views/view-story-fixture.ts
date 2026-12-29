import type { ConversationNode } from "../conversation-wire";
import { answered, KEY, READER, treeNode } from "../tree-fixtures";

const requirement = (id: string): string => `dispatch://requirement/${id}`;
/** The canonical address of an ask or a comment, as the read names a requirement's further sources. */
const said = (kind: "ask" | "comment", id: string): string => `dispatch://${KEY}/${kind}/${id}`;

let minute = 0;
const at = (): string =>
  new Date(Date.UTC(2026, 11, 14, 8, 0) + 7 * 60_000 * minute++).toISOString();

type NodeParts = Partial<ConversationNode> & Pick<ConversationNode, "id" | "kind" | "text">;

function person(partial: NodeParts, parent: ConversationNode | null = null): ConversationNode {
  return treeNode({ author: [READER], made_at: at(), ...partial }, parent);
}

function agent(partial: NodeParts, parent: ConversationNode | null = null): ConversationNode {
  return treeNode({ made_at: at(), ...partial }, parent);
}

function question(
  id: string,
  text: string,
  parent: ConversationNode | null,
  answer?: { readonly selected: readonly string[]; readonly text: string }
): ConversationNode {
  const asked = agent({ id, kind: "ask", text }, parent);
  return answer === undefined
    ? asked
    : answered(asked, { ...answer, at: at(), selected: [...answer.selected] });
}

/** A realistic conversation of more than forty nodes: a person and an architect write the spec of offline notes for a field team. The pictures of the views are drawn from it. */
export function storyNodes(): ConversationNode[] {
  minute = 0;
  const p1 = person({
    id: "c-story-p1",
    kind: "comment",
    text: "Our field team loses notes when the signal drops. Someone writes three paragraphs about a nest on a cliff path, presses save, the app spins, and when they look again at camp the note is gone.\n\nI want the app to stop pretending there is a connection when there is none. Writing must never depend on the network. Sending can wait; the words cannot be lost.\n\nWe are on the hill most days from seven to five, often with no signal at all for hours.",
  });
  const q1 = question(
    "a-story-q1",
    "When a note is written with no signal, where should it live until it can be sent: on the device, or nowhere until the connection is back and the writer tries again?",
    p1,
    {
      selected: ["On the device, sent later"],
      text: "On the device. The writer should not have to remember anything. They write, they put the phone in their pocket, and the note goes when it can. If I have to press a button later I will forget, and so will everyone else.",
    }
  );
  const r1 = agent(
    {
      id: "5c1e8a20-4b7d-4e93-9f12-0a6d3b8c7e41",
      kind: "requirement",
      state: "settled",
      text: "A note written with no connection is kept on the device and sent when a connection returns, without the writer doing anything.",
    },
    q1
  );
  const k1 = agent(
    {
      attributes: {
        negative_control:
          "the send-on-reconnect step is taken out: the test then finds no notes on the server.",
        when: "before_merge",
      },
      id: "8e2f4a61-9c3b-4d07-b5e8-1f7a2c9d6b30",
      kind: "check",
      serves: [requirement("5c1e8a20-4b7d-4e93-9f12-0a6d3b8c7e41")],
      state: "settled",
      text: "An end-to-end test cuts the network, writes three notes, restores the network and finds the three notes on the server in the order they were written.",
    },
    r1
  );
  const r2 = agent(
    {
      id: "2a9d6f13-7e48-4c15-8b20-6d3f1a9e4c72",
      kind: "requirement",
      state: "settled",
      text: "Each note shows whether it is on the server yet. A note that waits on the device carries a quiet mark beside its title, in the list and on the note itself, and the mark goes away by itself once the server has the note.\n\nThe mark says nothing while the note is being written: it appears only after the writer leaves the note, so it never interrupts a sentence.",
    },
    q1
  );
  const k2 = agent(
    {
      attributes: {
        negative_control:
          "the mark stays after the server answers: the row test then reads it on a sent note.",
        when: "before_merge",
      },
      id: "f04b7c29-3e61-4a8d-9d52-7b1e0c6f3a84",
      kind: "check",
      serves: [requirement("2a9d6f13-7e48-4c15-8b20-6d3f1a9e4c72")],
      state: "proposed",
      text: "A row test writes a note offline, reads the waiting mark in the list and on the note, lets the stub server accept it, and reads that the mark is gone from both places.",
    },
    r2
  );
  const r3 = agent(
    {
      id: "71c3e9b4-0d26-4f8a-a1e7-3c5b9d2f8a06",
      kind: "requirement",
      state: "gone",
      text: "A note that fails to send for 24 hours is deleted from the device to save space.",
    },
    q1
  );
  const r3why = person(
    {
      id: "c-story-r3-why",
      kind: "comment",
      text: "Never delete a researcher's words. Space is cheap; a lost observation is not.",
    },
    r3
  );
  const q1reply = agent(
    {
      id: "c-story-q1-reply",
      kind: "comment",
      text: "Understood. I will not propose any rule that removes a note without the writer's own word.",
    },
    q1
  );
  const q2 = question(
    "a-story-q2",
    "Two phones can change the same note while both are offline, for example when two people share an account on a survey. When the phones meet the server, what should happen to the two versions?",
    p1,
    {
      selected: ["Keep both, ask me"],
      text: "Keep both and ask. I would rather answer a question at camp than find that half of my morning was replaced by someone else's afternoon. Show me both and let me choose, or keep both if I cannot decide.",
    }
  );
  const r4 = agent(
    {
      id: "9b5a2d47-6c18-4e3f-8a90-2e7d4c1b6f53",
      informed_by: [said("ask", "a-story-q1")],
      kind: "requirement",
      state: "settled",
      text: "When two offline changes to the same note meet, both versions are kept and the writer is asked which one stays; no change is lost without the writer choosing it.",
    } as NodeParts,
    q2
  );
  const k3 = agent(
    {
      attributes: {
        negative_control:
          "the later change wins silently: the test then finds one version on the server.",
        when: "before_merge",
      },
      id: "3d8c1f62-a947-4b05-9e3d-5f2a8c7e1b94",
      kind: "check",
      serves: [
        requirement("9b5a2d47-6c18-4e3f-8a90-2e7d4c1b6f53"),
        requirement("5c1e8a20-4b7d-4e93-9f12-0a6d3b8c7e41"),
      ],
      state: "settled",
      text: "A sync test changes one note on two offline phones, brings both back, and finds both versions on the server and a question waiting for the writer.",
    },
    r4
  );
  const r5 = agent(
    {
      id: "c6e3a8f1-2b59-4d74-8c06-9a1f5e3d7b28",
      kind: "requirement",
      state: "proposed",
      text: "The question about two versions shows them side by side, each with the time it was written and the phone it came from, so the writer can tell them apart at a glance.",
    },
    q2
  );
  const q3 = question(
    "a-story-q3",
    "How long may a note wait on a phone before the app warns the writer that it has still not been sent?",
    p1,
    {
      selected: ["A day"],
      text: "A day. Less than that is normal on the hill and a warning would only teach people to ignore warnings. After a day something is wrong and I want to know.",
    }
  );
  const r6 = agent(
    {
      id: "e1f7b3c8-5a24-4f69-b0d2-8c4e6a9f1d37",
      kind: "requirement",
      state: "settled",
      text: "When a note has waited on the phone for more than 24 hours, the app warns the writer once, on the note and in the list of notes.",
    },
    q3
  );
  const k4 = agent(
    {
      attributes: {
        negative_control:
          "the app warns at every start instead of once: the test then counts two warnings.",
        when: "after_merge",
      },
      id: "4a6d9e21-8f37-4c50-a2b9-1d5e7c3f8a62",
      kind: "check",
      serves: [requirement("e1f7b3c8-5a24-4f69-b0d2-8c4e6a9f1d37")],
      state: "proposed",
      text: "A clock test holds a note offline for 25 hours of test time, restarts the app twice, and counts exactly one warning.",
    },
    r6
  );
  const p2 = person({
    id: "c-story-p2",
    kind: "comment",
    text: "Photos too. Half of our notes are a photo of a leaf or a track with two lines of text under it. If the text arrives and the photo does not, the note is useless.",
  });
  const q4 = question(
    "a-story-q4",
    "Should photos wait on the phone in the same way as text, even when they are large, or should the app send a smaller copy first?",
    p2,
    {
      selected: ["Same way, text first"],
      text: "The same way, but send the words first. A weak signal can carry two lines of text when it cannot carry a photo, and the words are what we search for later.",
    }
  );
  const r7 = agent(
    {
      id: "b8d2f6a3-1c47-4e95-9b30-7f4a2e8c5d16",
      kind: "requirement",
      state: "settled",
      text: "Photos attached to a note wait on the phone like the note's text, and the text of a note is sent before its photos, so a weak connection carries the words first.",
    },
    q4
  );
  const k5 = agent(
    {
      attributes: {
        negative_control:
          "the photo is sent before the text: the test then reads the photo's arrival first.",
        when: "before_merge",
      },
      id: "6f3a9c14-d258-4b7e-8e61-3a0c9f5b2d47",
      kind: "check",
      serves: [requirement("b8d2f6a3-1c47-4e95-9b30-7f4a2e8c5d16")],
      state: "settled",
      text: "A network test sends a note with two photos over a link held at 20 kilobits a second and reads that the server had the text before the first photo began.",
    },
    r7
  );
  const k6 = agent(
    {
      id: "0e7b4d58-3a16-4c92-b5f8-9d2e6a1c7b30",
      kind: "check",
      serves: [requirement("b8d2f6a3-1c47-4e95-9b30-7f4a2e8c5d16")],
      state: "gone",
      text: "A tester sends notes with photos on a slow network and judges by eye whether the text came first.",
    },
    r7
  );
  const k6why = person(
    {
      id: "c-story-k6-why",
      kind: "comment",
      text: "By eye is not a check. Measure the order.",
    },
    k6
  );
  const r8 = agent(
    {
      id: "a3c9e5f2-7d61-4b08-9a4e-2f8b6d1c3e75",
      kind: "requirement",
      state: "proposed",
      text: "A photo that still waits on the phone shows a small mark in its corner, and the mark goes when the server has the photo.",
    },
    q4
  );
  const q5 = question(
    "a-story-q5",
    "What is the largest photo the app should keep waiting on the phone? Some of the team's cameras write files of 40 MB.",
    p2
  );
  const p2reply = agent(
    {
      id: "c-story-p2-reply",
      kind: "comment",
      text: "While you think about the photo size, I am reading how the camera app on your phones stores its files, so the answer can rest on what the phones really do.",
    },
    p2
  );
  const c1 = person({
    id: "e9a4c2d7-6b13-4f58-8d0e-5c7a3f1b9e62",
    kind: "constraint",
    text: "The app must work on the phones the team already has: Android 11 and newer, with 3 GB of memory.",
  });
  const q6 = question(
    "a-story-q6",
    "Does that rule out keeping the waiting notes in the phone's shared storage, where a photo gallery or a cleaner app can see them?",
    c1,
    {
      selected: ["Private storage only"],
      text: "Keep them where only our app can reach them. People run cleaner apps that delete anything they do not understand, and a gallery app showing half-sent notes would confuse everyone.",
    }
  );
  const r9 = agent(
    {
      id: "d5b1f8e3-2c94-4a67-b3d0-8e6f2a4c9b18",
      informed_by: [said("ask", "a-story-q1")],
      kind: "requirement",
      state: "settled",
      text: "Waiting notes and photos are kept in the app's private storage, never in shared storage where another app could read or delete them.",
    } as NodeParts,
    q6
  );
  const k7 = agent(
    {
      attributes: {
        negative_control:
          "a waiting photo is written to the shared pictures folder: the storage test then finds a file outside the app's own folder.",
        when: "default_branch",
      },
      id: "7c2e9a46-1f83-4d5b-a0c7-6b4d8e2f1a59",
      kind: "check",
      serves: [requirement("d5b1f8e3-2c94-4a67-b3d0-8e6f2a4c9b18")],
      state: "settled",
      text: "A storage test writes a note with a photo offline and lists every file the app created; each one is inside the app's private folder.",
    },
    r9
  );
  const p3 = person({
    id: "c-story-p3",
    kind: "comment",
    text: "One more thing: when I come back to camp I want to see what went up and what did not, all in one place.",
  });
  const p3ask = agent(
    {
      id: "c-story-p3-ask",
      kind: "comment",
      text: "Would a list in Settings do, or do you want it on the home screen?",
    },
    p3
  );
  const p3answer = person(
    {
      id: "c-story-p3-answer",
      kind: "comment",
      text: "Home screen. I will not dig through Settings in the rain with cold hands.",
    },
    p3ask
  );
  const r10 = agent(
    {
      id: "1f6d3b9a-8e25-4c71-9f40-3a7c5e2d8b64",
      informed_by: [said("ask", "a-story-q3")],
      kind: "requirement",
      state: "proposed",
      text: "The home screen shows how many notes and photos wait on the phone, and one tap opens the list of them.",
    } as NodeParts,
    p3answer
  );
  const q7 = question(
    "a-story-q7",
    "Should the writer be able to send waiting notes by hand, or should sending only ever happen by itself?",
    p3,
    {
      selected: ["Both"],
      text: "Both. By itself first, and a button for the moment I know the signal is good for a minute, standing on the ridge.",
    }
  );
  const r11 = agent(
    {
      id: "8a4f2c7e-3b96-4d18-a5e0-9c1b7f3d6a25",
      kind: "requirement",
      state: "settled",
      text: "The list of waiting notes has one control that sends them all now; sending also goes on by itself in the background.",
    },
    q7
  );
  const k8 = agent(
    {
      attributes: {
        negative_control:
          "the control is hidden while sending goes on in the background: the row test then finds no control.",
        when: "before_merge",
      },
      id: "2e9c6a13-7f48-4b25-8d1a-4c6e9b3f7d50",
      kind: "check",
      serves: [
        requirement("8a4f2c7e-3b96-4d18-a5e0-9c1b7f3d6a25"),
        requirement("1f6d3b9a-8e25-4c71-9f40-3a7c5e2d8b64"),
      ],
      state: "proposed",
      text: "A row test opens the list from the home screen count, presses the send control, and reads that every waiting note reaches the stub server.",
    },
    r11
  );
  const q7reply = agent(
    {
      id: "c-story-q7-reply",
      kind: "comment",
      text: "I will propose a check for the count on the home screen once you have accepted that requirement.",
    },
    q7
  );
  const p4 = person({
    id: "c-story-p4",
    kind: "comment",
    text: "And none of this may drain the battery. People are out for ten hours and the phone is also their map and their torch.",
  });
  const r12 = person(
    {
      id: "4b8e1d6f-9a32-4c57-b2e9-7d3a5f8c1e06",
      kind: "requirement",
      state: "settled",
      text: "Trying to send waiting notes uses no more than 2% of the battery over a ten-hour day with no signal.",
    },
    p4
  );
  const k9 = agent(
    {
      attributes: {
        negative_control:
          "the app tries again every second instead of waiting longer each time: the measured drain then passes 2%.",
        when: "after_merge",
      },
      id: "9d3a7f25-6e14-4b80-a3c6-1e8f5b2d9a47",
      kind: "check",
      serves: [requirement("4b8e1d6f-9a32-4c57-b2e9-7d3a5f8c1e06")],
      state: "settled",
      text: "A device run on the lab phone holds airplane mode for ten hours with forty notes waiting and reads the battery drain that the system reports for the app.",
    },
    r12
  );
  const q8 = question(
    "a-story-q8",
    "When there is no signal at all, how often should the app try again?",
    p4,
    {
      selected: ["Wait longer each time"],
      text: "Wait longer each time, but not for ever: a quarter of an hour at most, so a note goes within fifteen minutes of walking back into signal.",
    }
  );
  const r13 = agent(
    {
      id: "6c1b8e4a-2f73-4d96-9e05-8b4a2c7f3d19",
      informed_by: [said("comment", "c-story-p4")],
      kind: "requirement",
      state: "settled",
      text: "With no connection, the app tries again after 30 seconds, then waits twice as long each time, up to 15 minutes between tries.",
    } as NodeParts,
    q8
  );
  return [
    p1,
    q1,
    r1,
    k1,
    r2,
    k2,
    r3,
    r3why,
    q1reply,
    q2,
    r4,
    k3,
    r5,
    q3,
    r6,
    k4,
    p2,
    q4,
    r7,
    k5,
    k6,
    k6why,
    r8,
    q5,
    p2reply,
    c1,
    q6,
    r9,
    k7,
    p3,
    p3ask,
    p3answer,
    r10,
    q7,
    r11,
    k8,
    q7reply,
    p4,
    r12,
    k9,
    q8,
    r13,
  ];
}
