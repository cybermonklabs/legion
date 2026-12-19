/** `main`'s measured result for each case and order: written by
 *  `bun e2e/witness/measure-merge-base.ts` from the merge base's records, single-build and
 *  cross-build, which agree on each.
 *
 *  The merge base: ed0d01bf81824b522e2e948778f0d7a65669313d, fc1cb8e5e8ba926a3186f79a3f8f0fa14b3b3ed0, the build process a
 *  served in the records measured.
 *  Measured from 1113 records, by the commits each names:
 *  - 50 records: source 26de74df5a3638aadb6f3cab3f58e46c5dd9593c,
 *    harness 26de74df5a3638aadb6f3cab3f58e46c5dd9593c,
 *    process a ed0d01bf81824b522e2e948778f0d7a65669313d,
 *    process b ed0d01bf81824b522e2e948778f0d7a65669313d
 *  - 560 records: source 77b314772f63004cb50bcaf04c666f225033882d,
 *    harness 77b314772f63004cb50bcaf04c666f225033882d,
 *    process a fc1cb8e5e8ba926a3186f79a3f8f0fa14b3b3ed0,
 *    process b d6e679c8b8210c99e2533c72925dae37894c6559
 *  - 16 records: source ed0d01bf81824b522e2e948778f0d7a65669313d,
 *    harness 26de74df5a3638aadb6f3cab3f58e46c5dd9593c,
 *    process a ed0d01bf81824b522e2e948778f0d7a65669313d
 *  - 52 records: source ed0d01bf81824b522e2e948778f0d7a65669313d,
 *    harness 26de74df5a3638aadb6f3cab3f58e46c5dd9593c,
 *    process a ed0d01bf81824b522e2e948778f0d7a65669313d,
 *    process b ed0d01bf81824b522e2e948778f0d7a65669313d
 *  - 94 records: source fc1cb8e5e8ba926a3186f79a3f8f0fa14b3b3ed0,
 *    harness 77b314772f63004cb50bcaf04c666f225033882d,
 *    process a fc1cb8e5e8ba926a3186f79a3f8f0fa14b3b3ed0
 *  - 341 records: source fc1cb8e5e8ba926a3186f79a3f8f0fa14b3b3ed0,
 *    harness 77b314772f63004cb50bcaf04c666f225033882d,
 *    process a fc1cb8e5e8ba926a3186f79a3f8f0fa14b3b3ed0,
 *    process b fc1cb8e5e8ba926a3186f79a3f8f0fa14b3b3ed0
 */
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
    "K-list-order-delete-item a-first",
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
            type: "ordered_list",
          },
        ],
        item: "KFIRST",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET" },
            { checked: null, text: "KLAST" },
          ],
          type: "ordered_list",
        },
        words: [{ marks: [], word: "KFIRST" }],
      },
    },
  ],
  [
    "K-list-order-delete-item b-first",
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
            type: "ordered_list",
          },
        ],
        item: "KFIRST",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET" },
            { checked: null, text: "KLAST" },
          ],
          type: "ordered_list",
        },
        words: [{ marks: [], word: "KFIRST" }],
      },
    },
  ],
  [
    "K-list-order-delete-item both-local",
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
            type: "ordered_list",
          },
        ],
        item: "KFIRST",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET" },
            { checked: null, text: "KLAST" },
          ],
          type: "ordered_list",
        },
        words: [{ marks: [], word: "KFIRST" }],
      },
    },
  ],
  [
    "K-list-order-delete-word a-first",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET KDROP" },
              { checked: null, text: "KLAST" },
            ],
            type: "ordered_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET KDROP" },
            { checked: null, text: "KLAST" },
          ],
          type: "ordered_list",
        },
        words: [
          { marks: [], word: "KTARGET" },
          { marks: [], word: "KDROP" },
        ],
      },
    },
  ],
  [
    "K-list-order-delete-word b-first",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET KDROP" },
              { checked: null, text: "KLAST" },
            ],
            type: "ordered_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET KDROP" },
            { checked: null, text: "KLAST" },
          ],
          type: "ordered_list",
        },
        words: [
          { marks: [], word: "KTARGET" },
          { marks: [], word: "KDROP" },
        ],
      },
    },
  ],
  [
    "K-list-order-delete-word both-local",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET KDROP" },
              { checked: null, text: "KLAST" },
            ],
            type: "ordered_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET KDROP" },
            { checked: null, text: "KLAST" },
          ],
          type: "ordered_list",
        },
        words: [
          { marks: [], word: "KTARGET" },
          { marks: [], word: "KDROP" },
        ],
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
    "K-list-order-toggle a-first",
    {
      lost: ["box checked=true of the item holding KTARGET"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: true, text: "KFIRST" },
              { checked: false, text: "KTARGET" },
              { checked: true, text: "KLAST" },
            ],
            type: "ordered_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: true, text: "KFIRST" },
            { checked: false, text: "KTARGET" },
            { checked: true, text: "KLAST" },
          ],
          type: "ordered_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-list-order-toggle b-first",
    {
      lost: ["box checked=true of the item holding KTARGET"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: true, text: "KFIRST" },
              { checked: false, text: "KTARGET" },
              { checked: true, text: "KLAST" },
            ],
            type: "ordered_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: true, text: "KFIRST" },
            { checked: false, text: "KTARGET" },
            { checked: true, text: "KLAST" },
          ],
          type: "ordered_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
      },
    },
  ],
  [
    "K-list-order-toggle both-local",
    {
      lost: ["box checked=true of the item holding KTARGET"],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: true, text: "KFIRST" },
              { checked: false, text: "KTARGET" },
              { checked: true, text: "KLAST" },
            ],
            type: "ordered_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: true, text: "KFIRST" },
            { checked: false, text: "KTARGET" },
            { checked: true, text: "KLAST" },
          ],
          type: "ordered_list",
        },
        words: [{ marks: [], word: "KTARGET" }],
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
    "K-markdown-markers-delete-item api-while-held",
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
        item: "KFIRST",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KFIRST" }],
      },
    },
  ],
  [
    "K-markdown-markers-delete-item page-before-api",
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
        item: "KFIRST",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET" },
            { checked: null, text: "KLAST" },
          ],
          type: "bullet_list",
        },
        words: [{ marks: [], word: "KFIRST" }],
      },
    },
  ],
  [
    "K-markdown-markers-delete-word api-while-held",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET KDROP" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET KDROP" },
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
    "K-markdown-markers-delete-word page-before-api",
    {
      lost: [],
      placement: {
        document: [
          "Intro",
          {
            items: [
              { checked: null, text: "KFIRST" },
              { checked: null, text: "KTARGET KDROP" },
              { checked: null, text: "KLAST" },
            ],
            type: "bullet_list",
          },
        ],
        item: "KTARGET",
        list: {
          items: [
            { checked: null, text: "KFIRST" },
            { checked: null, text: "KTARGET KDROP" },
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
    "K-markdown-markers-toggle api-while-held",
    {
      lost: ["box checked=true of the item holding KTARGET"],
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
    "K-markdown-markers-toggle page-before-api",
    {
      lost: ["box checked=true of the item holding KTARGET"],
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
    "T-api-delete-cut api-while-held",
    {
      lost: [],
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
    "T-api-delete-cut page-before-api",
    {
      lost: [],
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
    "T-menu-delete-cut a-first",
    {
      lost: [],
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
    "T-menu-delete-cut b-first",
    {
      lost: [],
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
    "T-menu-delete-cut both-local",
    {
      lost: [],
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
