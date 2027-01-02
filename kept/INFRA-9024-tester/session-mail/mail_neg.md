Each test named first was seen failing with a broken library.

By me, at this commit, for the new outcome: RI14 fails when the refused sign-in is not told, when it is told at every try, when it is not told again after a connection has stood, and when its reason is missing. MV6 fails when the unknown path is not told.

By me, at a1885016d728: mail of the replaced session dropped (SU1) or its loss not told (GP7); a lost project not told (RI3) or its topic not ended (FO12); the text of a CI event not taken (CI2); mail given again not shown or not marked (RC10); another session's live text let through (LV15); a false daemon instruction let through (both NF3); an open session message holds the roles (H1); after a move back the host gets what the library still held: my play failed, which is now the MV5 test.

By me, at aa98965feca8: one of the 25 waiting messages is lost in the move there (MV1).

By the implementer and the reviewer, on #21479: MV5, MV1 and R12, each with its own break.

These earlier breaks were not played again. Since aa98965feca8 the library changed in three places: the word for a refused sign-in (#21553), the word for an unknown path (#21598), and the pause before a list of topics is asked for again (#21809).

The check itself failed at a1885016d728 (result 14a46d24-18c0-45f3-bb71-2a4e38d0e1c1), when a move between the two ways of delivery had no such test.
