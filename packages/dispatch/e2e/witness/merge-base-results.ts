/** `main`'s measured result for each case and order: written by
 *  `bun e2e/witness/measure-merge-base.ts` from the merge base's records, single-build and
 *  cross-build, which agree on each. */
import type { MeasuredResult } from "./cases";

export const measuredAtMergeBase: ReadonlyMap<string, MeasuredResult> = new Map([
  [
    "K-api-move api-while-held",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KLASTKEPT" },
              { checked: null, text: "KTARGET" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KLASTKEPT" },
            { checked: null, text: "KTARGET" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-api-move page-before-api",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KLASTKEPT" },
              { checked: null, text: "KTARGET" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KLASTKEPT" },
            { checked: null, text: "KTARGET" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-api-move-delete-item api-while-held",
    {
      lost: ["word KLAST"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KFIRST",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KFIRST" }],
      },
    },
  ],
  [
    "K-api-move-delete-item page-before-api",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KFIRST",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KFIRST" }],
      },
      refused: true,
    },
  ],
  [
    "K-api-move-delete-word api-while-held",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KLAST" },
              { checked: null, text: "KTARGET KDROP" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KLAST" },
            { checked: null, text: "KTARGET KDROP" },
          ],
          type: "bullet_list",
        },
        words: [
          { marks: [], word: "KTARGET" },
          { marks: [], word: "KDROP" },
        ],
      },
    },
  ],
  [
    "K-api-move-delete-word page-before-api",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KLAST" },
              { checked: null, text: "KTARGET KDROP" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KLAST" },
            { checked: null, text: "KTARGET KDROP" },
          ],
          type: "bullet_list",
        },
        words: [
          { marks: [], word: "KTARGET" },
          { marks: [], word: "KDROP" },
        ],
      },
    },
  ],
  [
    "K-api-move-list api-while-held",
    {
      lost: ["box checked=true of the item holding ASECOND", "word KEPT", "word KNEW"],
      placement: {
        document: [
          "Intro",
          "Middle",
          {
            items: [
              { checked: false, text: "BFIRST" },
              { checked: false, text: "BSECOND" },
            ],
            type: "bullet_list",
          },
          {
            items: [
              { checked: false, text: "AFIRST" },
              { checked: false, text: "ASECOND" },
              { checked: false, text: "ATHIRD" },
            ],
            type: "bullet_list",
          },
        ],
        item: "ATHIRD",
        list: {
          items: [
            { checked: false, text: "AFIRST" },
            { checked: false, text: "ASECOND" },
            { checked: false, text: "ATHIRD" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "ATHIRD" }],
      },
    },
  ],
  [
    "K-api-move-list page-before-api",
    {
      lost: ["box checked=true of the item holding ASECOND", "word KEPT", "word KNEW"],
      placement: {
        document: [
          "Intro",
          "Middle",
          {
            items: [
              { checked: false, text: "BFIRST" },
              { checked: false, text: "BSECOND" },
            ],
            type: "bullet_list",
          },
          {
            items: [
              { checked: false, text: "AFIRST" },
              { checked: false, text: "ASECOND" },
              { checked: false, text: "ATHIRD" },
            ],
            type: "bullet_list",
          },
        ],
        item: "ATHIRD",
        list: {
          items: [
            { checked: false, text: "AFIRST" },
            { checked: false, text: "ASECOND" },
            { checked: false, text: "ATHIRD" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "ATHIRD" }],
      },
    },
  ],
  [
    "K-api-move-list-adjacent api-while-held",
    {
      lost: [
        "box checked=false of the item holding BSECOND",
        "box checked=true of the item holding ASECOND",
        "word KNEW",
      ],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: false, text: "BFIRSTKEPT" },
              { checked: true, text: "BSECOND" },
            ],
            type: "bullet_list",
          },
          {
            items: [
              { checked: false, text: "AFIRST" },
              { checked: false, text: "ASECOND" },
              { checked: false, text: "ATHIRD" },
            ],
            type: "bullet_list",
          },
        ],
        item: "ATHIRD",
        list: {
          items: [
            { checked: false, text: "AFIRST" },
            { checked: false, text: "ASECOND" },
            { checked: false, text: "ATHIRD" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "ATHIRD" }],
      },
    },
  ],
  [
    "K-api-move-list-adjacent page-before-api",
    {
      lost: [
        "box checked=false of the item holding BSECOND",
        "box checked=true of the item holding ASECOND",
        "word KNEW",
      ],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: false, text: "BFIRSTKEPT" },
              { checked: true, text: "BSECOND" },
            ],
            type: "bullet_list",
          },
          {
            items: [
              { checked: false, text: "AFIRST" },
              { checked: false, text: "ASECOND" },
              { checked: false, text: "ATHIRD" },
            ],
            type: "bullet_list",
          },
        ],
        item: "ATHIRD",
        list: {
          items: [
            { checked: false, text: "AFIRST" },
            { checked: false, text: "ASECOND" },
            { checked: false, text: "ATHIRD" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "ATHIRD" }],
      },
    },
  ],
  [
    "K-api-move-list-delete-second api-while-held",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          "Middle",
          {
            items: [
              { checked: false, text: "BFIRST" },
              { checked: false, text: "BSECOND" },
            ],
            type: "bullet_list",
          },
          {
            items: [
              { checked: false, text: "AFIRST" },
              { checked: false, text: "ASECOND" },
              { checked: false, text: "ATHIRD" },
            ],
            type: "bullet_list",
          },
        ],
        item: "ATHIRD",
        list: {
          items: [
            { checked: false, text: "AFIRST" },
            { checked: false, text: "ASECOND" },
            { checked: false, text: "ATHIRD" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "ATHIRD" }],
      },
    },
  ],
  [
    "K-api-move-list-delete-second page-before-api",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          "Middle",
          {
            items: [
              { checked: false, text: "BFIRST" },
              { checked: false, text: "BSECOND" },
            ],
            type: "bullet_list",
          },
          {
            items: [
              { checked: false, text: "AFIRST" },
              { checked: false, text: "ASECOND" },
              { checked: false, text: "ATHIRD" },
            ],
            type: "bullet_list",
          },
        ],
        item: "ATHIRD",
        list: {
          items: [
            { checked: false, text: "AFIRST" },
            { checked: false, text: "ASECOND" },
            { checked: false, text: "ATHIRD" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "ATHIRD" }],
      },
    },
  ],
  [
    "K-api-move-list-delete-third api-while-held",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          "Middle",
          {
            items: [
              { checked: false, text: "BFIRST" },
              { checked: false, text: "BSECOND" },
            ],
            type: "bullet_list",
          },
          {
            items: [
              { checked: false, text: "AFIRST" },
              { checked: false, text: "ASECOND" },
              { checked: false, text: "ATHIRD" },
            ],
            type: "bullet_list",
          },
        ],
        item: "ASECOND",
        list: {
          items: [
            { checked: false, text: "AFIRST" },
            { checked: false, text: "ASECOND" },
            { checked: false, text: "ATHIRD" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "ASECOND" }],
      },
    },
  ],
  [
    "K-api-move-list-delete-third page-before-api",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          "Middle",
          {
            items: [
              { checked: false, text: "BFIRST" },
              { checked: false, text: "BSECOND" },
            ],
            type: "bullet_list",
          },
          {
            items: [
              { checked: false, text: "AFIRST" },
              { checked: false, text: "ASECOND" },
              { checked: false, text: "ATHIRD" },
            ],
            type: "bullet_list",
          },
        ],
        item: "ASECOND",
        list: {
          items: [
            { checked: false, text: "AFIRST" },
            { checked: false, text: "ASECOND" },
            { checked: false, text: "ATHIRD" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "ASECOND" }],
      },
    },
  ],
  [
    "K-api-move-list-delete-word api-while-held",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          "Middle",
          {
            items: [
              { checked: false, text: "BFIRST" },
              { checked: false, text: "BSECOND" },
            ],
            type: "bullet_list",
          },
          {
            items: [
              { checked: false, text: "AFIRST" },
              { checked: false, text: "ASECOND ADROP" },
              { checked: false, text: "ATHIRD" },
            ],
            type: "bullet_list",
          },
        ],
        item: "ASECOND",
        list: {
          items: [
            { checked: false, text: "AFIRST" },
            { checked: false, text: "ASECOND ADROP" },
            { checked: false, text: "ATHIRD" },
          ],
          type: "bullet_list",
        },
        words: [
          { marks: [], word: "ASECOND" },
          { marks: [], word: "ADROP" },
        ],
      },
    },
  ],
  [
    "K-api-move-list-delete-word page-before-api",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          "Middle",
          {
            items: [
              { checked: false, text: "BFIRST" },
              { checked: false, text: "BSECOND" },
            ],
            type: "bullet_list",
          },
          {
            items: [
              { checked: false, text: "AFIRST" },
              { checked: false, text: "ASECOND ADROP" },
              { checked: false, text: "ATHIRD" },
            ],
            type: "bullet_list",
          },
        ],
        item: "ASECOND",
        list: {
          items: [
            { checked: false, text: "AFIRST" },
            { checked: false, text: "ASECOND ADROP" },
            { checked: false, text: "ATHIRD" },
          ],
          type: "bullet_list",
        },
        words: [
          { marks: [], word: "ASECOND" },
          { marks: [], word: "ADROP" },
        ],
      },
    },
  ],
  [
    "K-api-move-nested api-while-held",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KLAST" },
              {
                checked: null,
                text: "KFIRST",
                list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
              },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KLAST" },
            {
              checked: null,
              text: "KFIRST",
              list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
            },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-api-move-nested page-before-api",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KLAST" },
              {
                checked: null,
                text: "KFIRST",
                list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
              },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KLAST" },
            {
              checked: null,
              text: "KFIRST",
              list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
            },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-api-move-nested-strong api-while-held",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KLAST" },
              {
                checked: null,
                text: "KFIRST",
                list: {
                  items: [{ checked: null, text: "KTARGET STRONGTAIL" }],
                  type: "bullet_list",
                },
              },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KLAST" },
            {
              checked: null,
              text: "KFIRST",
              list: { items: [{ checked: null, text: "KTARGET STRONGTAIL" }], type: "bullet_list" },
            },
          ],
          type: "bullet_list",
        },
        words: [
          { marks: ["strong"], word: "KTARGET" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "K-api-move-nested-strong page-before-api",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KLAST" },
              {
                checked: null,
                text: "KFIRST",
                list: {
                  items: [{ checked: null, text: "KTARGET STRONGTAIL" }],
                  type: "bullet_list",
                },
              },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KLAST" },
            {
              checked: null,
              text: "KFIRST",
              list: { items: [{ checked: null, text: "KTARGET STRONGTAIL" }], type: "bullet_list" },
            },
          ],
          type: "bullet_list",
        },
        words: [
          { marks: ["strong"], word: "KTARGET" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "K-api-move-paragraph api-while-held",
    {
      lost: [],
      placement: {
        blocks: ["PFIRST", "PLASTKEPT", "PTARGET"],
        paragraph: "PLAST",
        words: [{ marks: [], word: "PLASTKEPT" }],
      },
    },
  ],
  [
    "K-api-move-paragraph page-before-api",
    {
      lost: [],
      placement: {
        blocks: ["PFIRST", "PLASTKEPT", "PTARGET"],
        paragraph: "PLAST",
        words: [{ marks: [], word: "PLASTKEPT" }],
      },
    },
  ],
  [
    "K-api-move-strong api-while-held",
    {
      lost: ["word KLAST"],
      duplicated: ["fragment K within KKEPTLAST", "fragment LAST within KKEPTLAST"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KKEPTLAST" },
              { checked: null, text: "KTARGET STRONGTAIL" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KKEPTLAST" },
            { checked: null, text: "KTARGET STRONGTAIL" },
          ],
          type: "bullet_list",
        },
        words: [
          { marks: ["strong"], word: "KTARGET" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "K-api-move-strong page-before-api",
    {
      lost: ["word KLAST"],
      duplicated: ["fragment K within KKEPTLAST", "fragment LAST within KKEPTLAST"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KKEPTLAST" },
              { checked: null, text: "KTARGET STRONGTAIL" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KKEPTLAST" },
            { checked: null, text: "KTARGET STRONGTAIL" },
          ],
          type: "bullet_list",
        },
        words: [
          { marks: ["strong"], word: "KTARGET" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "K-api-move-toggle api-while-held",
    {
      lost: ["box checked=true of the item holding KTARGET"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: true, text: "KFIRST" },
              { checked: true, text: "KLAST" },
              { checked: false, text: "KTARGET" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: true, text: "KFIRST" },
            { checked: true, text: "KLAST" },
            { checked: false, text: "KTARGET" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-api-move-toggle page-before-api",
    {
      lost: ["box checked=true of the item holding KTARGET"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: true, text: "KFIRST" },
              { checked: true, text: "KLAST" },
              { checked: false, text: "KTARGET" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: true, text: "KFIRST" },
            { checked: true, text: "KLAST" },
            { checked: false, text: "KTARGET" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-drag a-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KTARGET" },
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KTARGET" },
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-drag b-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KTARGET" },
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KTARGET" },
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-drag both-local",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KTARGET" },
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KTARGET" },
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-drag-strong a-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KTARGET STRONGTAIL" },
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KTARGET STRONGTAIL" },
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [
          { marks: ["strong"], word: "KTARGET" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "K-drag-strong b-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KTARGET STRONGTAIL" },
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KTARGET STRONGTAIL" },
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [
          { marks: ["strong"], word: "KTARGET" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "K-drag-strong both-local",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KTARGET STRONGTAIL" },
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KTARGET STRONGTAIL" },
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [
          { marks: ["strong"], word: "KTARGET" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "K-list-order a-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET" },
              { checked: null, text: "KLAST" },
            ],
            type: "ordered_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET" },
            { checked: null, text: "KLAST" },
          ],
          type: "ordered_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-list-order b-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET" },
              { checked: null, text: "KLAST" },
            ],
            type: "ordered_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET" },
            { checked: null, text: "KLAST" },
          ],
          type: "ordered_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-list-order both-local",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET" },
              { checked: null, text: "KLAST" },
            ],
            type: "ordered_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET" },
            { checked: null, text: "KLAST" },
          ],
          type: "ordered_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-list-order-strong a-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET STRONGTAIL" },
              { checked: null, text: "KLAST" },
            ],
            type: "ordered_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET STRONGTAIL" },
            { checked: null, text: "KLAST" },
          ],
          type: "ordered_list",
        },
        words: [
          { marks: ["strong"], word: "KTARGET" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "K-list-order-strong b-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET STRONGTAIL" },
              { checked: null, text: "KLAST" },
            ],
            type: "ordered_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET STRONGTAIL" },
            { checked: null, text: "KLAST" },
          ],
          type: "ordered_list",
        },
        words: [
          { marks: ["strong"], word: "KTARGET" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "K-list-order-strong both-local",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET STRONGTAIL" },
              { checked: null, text: "KLAST" },
            ],
            type: "ordered_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET STRONGTAIL" },
            { checked: null, text: "KLAST" },
          ],
          type: "ordered_list",
        },
        words: [
          { marks: ["strong"], word: "KTARGET" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "K-markdown-markers api-while-held",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-markdown-markers page-before-api",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-markdown-markers-checked api-while-held",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: false, text: "KFIRST" },
              { checked: true, text: "KTARGET" },
              { checked: false, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: false, text: "KFIRST" },
            { checked: true, text: "KTARGET" },
            { checked: false, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-markdown-markers-checked page-before-api",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: false, text: "KFIRST" },
              { checked: true, text: "KTARGET" },
              { checked: false, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: false, text: "KFIRST" },
            { checked: true, text: "KTARGET" },
            { checked: false, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-markdown-markers-strong api-while-held",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET STRONGTAIL" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET STRONGTAIL" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [
          { marks: ["strong"], word: "KTARGET" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "K-markdown-markers-strong page-before-api",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET STRONGTAIL" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET STRONGTAIL" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [
          { marks: ["strong"], word: "KTARGET" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "K-markdown-markers-unchecked api-while-held",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: true, text: "KFIRST" },
              { checked: false, text: "KTARGET" },
              { checked: true, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: true, text: "KFIRST" },
            { checked: false, text: "KTARGET" },
            { checked: true, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-markdown-markers-unchecked page-before-api",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: true, text: "KFIRST" },
              { checked: false, text: "KTARGET" },
              { checked: true, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: true, text: "KFIRST" },
            { checked: false, text: "KTARGET" },
            { checked: true, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-markdown-replace api-while-held",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-markdown-replace page-before-api",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-markdown-replace-strong api-while-held",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET STRONGTAIL" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET STRONGTAIL" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [
          { marks: ["strong"], word: "KTARGET" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "K-markdown-replace-strong page-before-api",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET STRONGTAIL" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET STRONGTAIL" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [
          { marks: ["strong"], word: "KTARGET" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "K-move-down a-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KLAST" },
              { checked: null, text: "KTARGET" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KLAST" },
            { checked: null, text: "KTARGET" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-move-down b-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KLAST" },
              { checked: null, text: "KTARGET" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KLAST" },
            { checked: null, text: "KTARGET" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-move-down both-local",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KLAST" },
              { checked: null, text: "KTARGET" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KLAST" },
            { checked: null, text: "KTARGET" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-move-down-strong a-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KLAST" },
              { checked: null, text: "KTARGET STRONGTAIL" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KLAST" },
            { checked: null, text: "KTARGET STRONGTAIL" },
          ],
          type: "bullet_list",
        },
        words: [
          { marks: ["strong"], word: "KTARGET" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "K-move-down-strong b-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KLAST" },
              { checked: null, text: "KTARGET STRONGTAIL" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KLAST" },
            { checked: null, text: "KTARGET STRONGTAIL" },
          ],
          type: "bullet_list",
        },
        words: [
          { marks: ["strong"], word: "KTARGET" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "K-move-down-strong both-local",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KLAST" },
              { checked: null, text: "KTARGET STRONGTAIL" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KLAST" },
            { checked: null, text: "KTARGET STRONGTAIL" },
          ],
          type: "bullet_list",
        },
        words: [
          { marks: ["strong"], word: "KTARGET" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "K-move-up a-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KTARGET" },
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KTARGET" },
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-move-up b-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KTARGET" },
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KTARGET" },
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-move-up both-local",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KTARGET" },
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KTARGET" },
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-move-up-strong a-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KTARGET STRONGTAIL" },
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KTARGET STRONGTAIL" },
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [
          { marks: ["strong"], word: "KTARGET" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "K-move-up-strong b-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KTARGET STRONGTAIL" },
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KTARGET STRONGTAIL" },
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [
          { marks: ["strong"], word: "KTARGET" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "K-move-up-strong both-local",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KTARGET STRONGTAIL" },
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KTARGET STRONGTAIL" },
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [
          { marks: ["strong"], word: "KTARGET" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "K-redo-delete-drag a-first",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KTARGET" },
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KFIRST",
        list: {
          items: [
            { checked: null, text: "KTARGET" },
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KFIRST" }],
      },
    },
  ],
  [
    "K-redo-delete-drag b-first",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KTARGET" },
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KFIRST",
        list: {
          items: [
            { checked: null, text: "KTARGET" },
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KFIRST" }],
      },
    },
  ],
  [
    "K-redo-delete-drag both-local",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KTARGET" },
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KFIRST",
        list: {
          items: [
            { checked: null, text: "KTARGET" },
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KFIRST" }],
      },
    },
  ],
  [
    "K-redo-delete-retype a-first",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KFIRST",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KFIRST" }],
      },
    },
  ],
  [
    "K-redo-delete-retype b-first",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KFIRST",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KFIRST" }],
      },
    },
  ],
  [
    "K-redo-delete-retype both-local",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KFIRST",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KFIRST" }],
      },
    },
  ],
  [
    "K-redo-delete-tab a-first",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: null,
                text: "KFIRST",
                list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
              },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KFIRST",
        list: {
          items: [
            {
              checked: null,
              text: "KFIRST",
              list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
            },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KFIRST" }],
      },
    },
  ],
  [
    "K-redo-delete-tab b-first",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: null,
                text: "KFIRST",
                list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
              },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KFIRST",
        list: {
          items: [
            {
              checked: null,
              text: "KFIRST",
              list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
            },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KFIRST" }],
      },
    },
  ],
  [
    "K-redo-delete-tab both-local",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: null,
                text: "KFIRST",
                list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
              },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KFIRST",
        list: {
          items: [
            {
              checked: null,
              text: "KFIRST",
              list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
            },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KFIRST" }],
      },
    },
  ],
  [
    "K-set-markup a-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET" },
              { checked: null, text: "KLAST" },
            ],
            type: "ordered_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET" },
            { checked: null, text: "KLAST" },
          ],
          type: "ordered_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-set-markup b-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET" },
              { checked: null, text: "KLAST" },
            ],
            type: "ordered_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET" },
            { checked: null, text: "KLAST" },
          ],
          type: "ordered_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-set-markup both-local",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET" },
              { checked: null, text: "KLAST" },
            ],
            type: "ordered_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET" },
            { checked: null, text: "KLAST" },
          ],
          type: "ordered_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-set-markup-strong a-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET STRONGTAIL" },
              { checked: null, text: "KLAST" },
            ],
            type: "ordered_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET STRONGTAIL" },
            { checked: null, text: "KLAST" },
          ],
          type: "ordered_list",
        },
        words: [
          { marks: ["strong"], word: "KTARGET" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "K-set-markup-strong b-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET STRONGTAIL" },
              { checked: null, text: "KLAST" },
            ],
            type: "ordered_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET STRONGTAIL" },
            { checked: null, text: "KLAST" },
          ],
          type: "ordered_list",
        },
        words: [
          { marks: ["strong"], word: "KTARGET" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "K-set-markup-strong both-local",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET STRONGTAIL" },
              { checked: null, text: "KLAST" },
            ],
            type: "ordered_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET STRONGTAIL" },
            { checked: null, text: "KLAST" },
          ],
          type: "ordered_list",
        },
        words: [
          { marks: ["strong"], word: "KTARGET" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "K-shift-tab a-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-shift-tab b-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-shift-tab both-local",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-shift-tab-checked a-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: false, text: "KFIRST" },
              { checked: true, text: "KTARGET" },
              { checked: false, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: false, text: "KFIRST" },
            { checked: true, text: "KTARGET" },
            { checked: false, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-shift-tab-checked b-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: false, text: "KFIRST" },
              { checked: true, text: "KTARGET" },
              { checked: false, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: false, text: "KFIRST" },
            { checked: true, text: "KTARGET" },
            { checked: false, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-shift-tab-checked both-local",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: false, text: "KFIRST" },
              { checked: true, text: "KTARGET" },
              { checked: false, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: false, text: "KFIRST" },
            { checked: true, text: "KTARGET" },
            { checked: false, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-shift-tab-strong a-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET STRONGTAIL" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET STRONGTAIL" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [
          { marks: ["strong"], word: "KTARGET" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "K-shift-tab-strong b-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET STRONGTAIL" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET STRONGTAIL" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [
          { marks: ["strong"], word: "KTARGET" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "K-shift-tab-strong both-local",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET STRONGTAIL" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET STRONGTAIL" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [
          { marks: ["strong"], word: "KTARGET" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "K-shift-tab-unchecked a-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: true, text: "KFIRST" },
              { checked: false, text: "KTARGET" },
              { checked: true, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: true, text: "KFIRST" },
            { checked: false, text: "KTARGET" },
            { checked: true, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-shift-tab-unchecked b-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: true, text: "KFIRST" },
              { checked: false, text: "KTARGET" },
              { checked: true, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: true, text: "KFIRST" },
            { checked: false, text: "KTARGET" },
            { checked: true, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-shift-tab-unchecked both-local",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: true, text: "KFIRST" },
              { checked: false, text: "KTARGET" },
              { checked: true, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: true, text: "KFIRST" },
            { checked: false, text: "KTARGET" },
            { checked: true, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-tab a-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: null,
                text: "KFIRST",
                list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
              },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            {
              checked: null,
              text: "KFIRST",
              list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
            },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-tab b-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: null,
                text: "KFIRST",
                list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
              },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            {
              checked: null,
              text: "KFIRST",
              list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
            },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-tab b-offline",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: null,
                text: "KFIRST",
                list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
              },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            {
              checked: null,
              text: "KFIRST",
              list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
            },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-tab both-local",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: null,
                text: "KFIRST",
                list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
              },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            {
              checked: null,
              text: "KFIRST",
              list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
            },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-tab-api-word api-while-held",
    {
      lost: ["word KAPI", "word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: null,
                text: "KFIRST",
                list: { items: [{ checked: null, text: "KTARGET KDROP" }], type: "bullet_list" },
              },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            {
              checked: null,
              text: "KFIRST",
              list: { items: [{ checked: null, text: "KTARGET KDROP" }], type: "bullet_list" },
            },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [
          { marks: [], word: "KTARGET" },
          { marks: [], word: "KDROP" },
        ],
      },
    },
  ],
  [
    "K-tab-api-word page-before-api",
    {
      lost: ["word KAPI", "word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: null,
                text: "KFIRST",
                list: { items: [{ checked: null, text: "KTARGET KDROP" }], type: "bullet_list" },
              },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            {
              checked: null,
              text: "KFIRST",
              list: { items: [{ checked: null, text: "KTARGET KDROP" }], type: "bullet_list" },
            },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [
          { marks: [], word: "KTARGET" },
          { marks: [], word: "KDROP" },
        ],
      },
      refused: true,
    },
  ],
  [
    "K-tab-checked a-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: false,
                text: "KFIRST",
                list: { items: [{ checked: true, text: "KTARGET" }], type: "bullet_list" },
              },
              { checked: false, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            {
              checked: false,
              text: "KFIRST",
              list: { items: [{ checked: true, text: "KTARGET" }], type: "bullet_list" },
            },
            { checked: false, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-tab-checked b-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: false,
                text: "KFIRST",
                list: { items: [{ checked: true, text: "KTARGET" }], type: "bullet_list" },
              },
              { checked: false, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            {
              checked: false,
              text: "KFIRST",
              list: { items: [{ checked: true, text: "KTARGET" }], type: "bullet_list" },
            },
            { checked: false, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-tab-checked both-local",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: false,
                text: "KFIRST",
                list: { items: [{ checked: true, text: "KTARGET" }], type: "bullet_list" },
              },
              { checked: false, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            {
              checked: false,
              text: "KFIRST",
              list: { items: [{ checked: true, text: "KTARGET" }], type: "bullet_list" },
            },
            { checked: false, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-tab-delete-item a-first",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: null,
                text: "KFIRST",
                list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
              },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KFIRST",
        list: {
          items: [
            {
              checked: null,
              text: "KFIRST",
              list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
            },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KFIRST" }],
      },
    },
  ],
  [
    "K-tab-delete-item b-first",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: null,
                text: "KFIRST",
                list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
              },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KFIRST",
        list: {
          items: [
            {
              checked: null,
              text: "KFIRST",
              list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
            },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KFIRST" }],
      },
    },
  ],
  [
    "K-tab-delete-item both-local",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: null,
                text: "KFIRST",
                list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
              },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KFIRST",
        list: {
          items: [
            {
              checked: null,
              text: "KFIRST",
              list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
            },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KFIRST" }],
      },
    },
  ],
  [
    "K-tab-delete-word a-first",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: null,
                text: "KFIRST",
                list: { items: [{ checked: null, text: "KTARGET KDROP" }], type: "bullet_list" },
              },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            {
              checked: null,
              text: "KFIRST",
              list: { items: [{ checked: null, text: "KTARGET KDROP" }], type: "bullet_list" },
            },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [
          { marks: [], word: "KTARGET" },
          { marks: [], word: "KDROP" },
        ],
      },
    },
  ],
  [
    "K-tab-delete-word b-first",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: null,
                text: "KFIRST",
                list: { items: [{ checked: null, text: "KTARGET KDROP" }], type: "bullet_list" },
              },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            {
              checked: null,
              text: "KFIRST",
              list: { items: [{ checked: null, text: "KTARGET KDROP" }], type: "bullet_list" },
            },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [
          { marks: [], word: "KTARGET" },
          { marks: [], word: "KDROP" },
        ],
      },
    },
  ],
  [
    "K-tab-delete-word both-local",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: null,
                text: "KFIRST",
                list: { items: [{ checked: null, text: "KTARGET KDROP" }], type: "bullet_list" },
              },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            {
              checked: null,
              text: "KFIRST",
              list: { items: [{ checked: null, text: "KTARGET KDROP" }], type: "bullet_list" },
            },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [
          { marks: [], word: "KTARGET" },
          { marks: [], word: "KDROP" },
        ],
      },
    },
  ],
  [
    "K-tab-redo a-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: null,
                text: "KFIRST",
                list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
              },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            {
              checked: null,
              text: "KFIRST",
              list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
            },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-tab-redo b-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: null,
                text: "KFIRST",
                list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
              },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            {
              checked: null,
              text: "KFIRST",
              list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
            },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-tab-redo both-local",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: null,
                text: "KFIRST",
                list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
              },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            {
              checked: null,
              text: "KFIRST",
              list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
            },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-tab-strong a-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: null,
                text: "KFIRST",
                list: {
                  items: [{ checked: null, text: "KTARGET STRONGTAIL" }],
                  type: "bullet_list",
                },
              },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            {
              checked: null,
              text: "KFIRST",
              list: { items: [{ checked: null, text: "KTARGET STRONGTAIL" }], type: "bullet_list" },
            },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [
          { marks: ["strong"], word: "KTARGET" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "K-tab-strong b-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: null,
                text: "KFIRST",
                list: {
                  items: [{ checked: null, text: "KTARGET STRONGTAIL" }],
                  type: "bullet_list",
                },
              },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            {
              checked: null,
              text: "KFIRST",
              list: { items: [{ checked: null, text: "KTARGET STRONGTAIL" }], type: "bullet_list" },
            },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [
          { marks: ["strong"], word: "KTARGET" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "K-tab-strong both-local",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: null,
                text: "KFIRST",
                list: {
                  items: [{ checked: null, text: "KTARGET STRONGTAIL" }],
                  type: "bullet_list",
                },
              },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            {
              checked: null,
              text: "KFIRST",
              list: { items: [{ checked: null, text: "KTARGET STRONGTAIL" }], type: "bullet_list" },
            },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [
          { marks: ["strong"], word: "KTARGET" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "K-tab-toggle a-first",
    {
      lost: ["box checked=true of the item holding KTARGET"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: true,
                text: "KFIRST",
                list: { items: [{ checked: false, text: "KTARGET" }], type: "bullet_list" },
              },
              { checked: true, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            {
              checked: true,
              text: "KFIRST",
              list: { items: [{ checked: false, text: "KTARGET" }], type: "bullet_list" },
            },
            { checked: true, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-tab-toggle b-first",
    {
      lost: ["box checked=true of the item holding KTARGET"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: true,
                text: "KFIRST",
                list: { items: [{ checked: false, text: "KTARGET" }], type: "bullet_list" },
              },
              { checked: true, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            {
              checked: true,
              text: "KFIRST",
              list: { items: [{ checked: false, text: "KTARGET" }], type: "bullet_list" },
            },
            { checked: true, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-tab-toggle both-local",
    {
      lost: ["box checked=true of the item holding KTARGET"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: true,
                text: "KFIRST",
                list: { items: [{ checked: false, text: "KTARGET" }], type: "bullet_list" },
              },
              { checked: true, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            {
              checked: true,
              text: "KFIRST",
              list: { items: [{ checked: false, text: "KTARGET" }], type: "bullet_list" },
            },
            { checked: true, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-tab-unchecked a-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: true,
                text: "KFIRST",
                list: { items: [{ checked: false, text: "KTARGET" }], type: "bullet_list" },
              },
              { checked: true, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            {
              checked: true,
              text: "KFIRST",
              list: { items: [{ checked: false, text: "KTARGET" }], type: "bullet_list" },
            },
            { checked: true, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-tab-unchecked b-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: true,
                text: "KFIRST",
                list: { items: [{ checked: false, text: "KTARGET" }], type: "bullet_list" },
              },
              { checked: true, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            {
              checked: true,
              text: "KFIRST",
              list: { items: [{ checked: false, text: "KTARGET" }], type: "bullet_list" },
            },
            { checked: true, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-tab-unchecked both-local",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: true,
                text: "KFIRST",
                list: { items: [{ checked: false, text: "KTARGET" }], type: "bullet_list" },
              },
              { checked: true, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            {
              checked: true,
              text: "KFIRST",
              list: { items: [{ checked: false, text: "KTARGET" }], type: "bullet_list" },
            },
            { checked: true, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-tab-undo a-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: null,
                text: "KFIRST",
                list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
              },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            {
              checked: null,
              text: "KFIRST",
              list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
            },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-tab-undo b-first",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: null,
                text: "KFIRST",
                list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
              },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            {
              checked: null,
              text: "KFIRST",
              list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
            },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-tab-undo both-local",
    {
      lost: ["word KEPT"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: null,
                text: "KFIRST",
                list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
              },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            {
              checked: null,
              text: "KFIRST",
              list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
            },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-undo-delete-drag a-first",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KTARGET" },
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KTARGET" },
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-undo-delete-retype a-first",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-undo-delete-tab a-first",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          {
            items: [
              {
                checked: null,
                text: "KFIRST",
                list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
              },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            {
              checked: null,
              text: "KFIRST",
              list: { items: [{ checked: null, text: "KTARGET" }], type: "bullet_list" },
            },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "T-api-delete-row api-while-held",
    {
      lost: ["word KEPT"],
      placement: {
        cell: { column: 0, row: 0 },
        table: {
          headerRows: 1,
          rows: [
            ["A1", "A2"],
            ["B1", "B2"],
          ],
        },
        words: [{ marks: ["strong"], word: "A1" }],
      },
    },
  ],
  [
    "T-api-delete-row page-before-api",
    {
      lost: ["word KEPT"],
      placement: {
        cell: { column: 0, row: 0 },
        table: {
          headerRows: 1,
          rows: [
            ["A1", "A2"],
            ["B1", "B2"],
          ],
        },
        words: [{ marks: ["strong"], word: "A1" }],
      },
    },
  ],
  [
    "T-api-delete-row-strong api-while-held",
    {
      lost: ["word KEPT"],
      placement: {
        cell: { column: 0, row: 0 },
        table: {
          headerRows: 1,
          rows: [
            ["A1 STRONGTAIL", "A2"],
            ["B1", "B2"],
          ],
        },
        words: [
          { marks: ["strong"], word: "A1" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "T-api-delete-row-strong page-before-api",
    {
      lost: ["word KEPT"],
      placement: {
        cell: { column: 0, row: 0 },
        table: {
          headerRows: 1,
          rows: [
            ["A1 STRONGTAIL", "A2"],
            ["B1", "B2"],
          ],
        },
        words: [
          { marks: ["strong"], word: "A1" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "T-menu-delete-type a-first",
    {
      lost: ["word KEPT"],
      placement: {
        cell: { column: 0, row: 0 },
        table: {
          headerRows: 1,
          rows: [
            ["A1", "A2"],
            ["B1", "B2"],
          ],
        },
        words: [{ marks: ["strong"], word: "A1" }],
      },
    },
  ],
  [
    "T-menu-delete-type b-first",
    {
      lost: ["word KEPT"],
      placement: {
        cell: { column: 0, row: 0 },
        table: {
          headerRows: 1,
          rows: [
            ["A1", "A2"],
            ["B1", "B2"],
          ],
        },
        words: [{ marks: ["strong"], word: "A1" }],
      },
    },
  ],
  [
    "T-menu-delete-type both-local",
    {
      lost: ["word KEPT"],
      placement: {
        cell: { column: 0, row: 0 },
        table: {
          headerRows: 1,
          rows: [
            ["A1", "A2"],
            ["B1", "B2"],
          ],
        },
        words: [{ marks: ["strong"], word: "A1" }],
      },
    },
  ],
  [
    "T-menu-delete-type-strong a-first",
    {
      lost: ["word KEPT"],
      placement: {
        cell: { column: 0, row: 0 },
        table: {
          headerRows: 1,
          rows: [
            ["A1 STRONGTAIL", "A2"],
            ["B1", "B2"],
          ],
        },
        words: [
          { marks: ["strong"], word: "A1" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "T-menu-delete-type-strong b-first",
    {
      lost: ["word KEPT"],
      placement: {
        cell: { column: 0, row: 0 },
        table: {
          headerRows: 1,
          rows: [
            ["A1 STRONGTAIL", "A2"],
            ["B1", "B2"],
          ],
        },
        words: [
          { marks: ["strong"], word: "A1" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "T-menu-delete-type-strong both-local",
    {
      lost: ["word KEPT"],
      placement: {
        cell: { column: 0, row: 0 },
        table: {
          headerRows: 1,
          rows: [
            ["A1 STRONGTAIL", "A2"],
            ["B1", "B2"],
          ],
        },
        words: [
          { marks: ["strong"], word: "A1" },
          { marks: ["strong"], word: "STRONGTAIL" },
        ],
      },
    },
  ],
  [
    "T-repair-promote-type a-first",
    {
      lost: ["word KEPT"],
      placement: {
        cell: { column: 0, row: 0 },
        table: {
          headerRows: 1,
          rows: [
            ["A1", "A2"],
            ["B1", "B2"],
          ],
        },
        words: [{ marks: ["strong"], word: "A1" }],
      },
    },
  ],
  [
    "T-repair-promote-type b-first",
    {
      lost: ["word KEPT"],
      placement: {
        cell: { column: 0, row: 0 },
        table: {
          headerRows: 1,
          rows: [
            ["A1", "A2"],
            ["B1", "B2"],
          ],
        },
        words: [{ marks: ["strong"], word: "A1" }],
      },
    },
  ],
  [
    "T-repair-promote-type both-local",
    {
      lost: ["word KEPT"],
      placement: {
        cell: { column: 0, row: 0 },
        table: {
          headerRows: 1,
          rows: [
            ["A1", "A2"],
            ["B1", "B2"],
          ],
        },
        words: [{ marks: ["strong"], word: "A1" }],
      },
    },
  ],
]);
