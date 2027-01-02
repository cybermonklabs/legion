test(dispatch): count readings where a stored text is read without a render

Three tests that came with main took a render of a version as the sign
that its text was read again. A stored text is now read and not written
anew, so they count what the codec reads. The owner lock's tracer counts
both, so neither may happen under the lock.

An excerpt pass records a version that holds the document in another
spelling, whatever schema its row names, as it does for a version of
another writer. A version with other words stays a mismatch. The test of
that rule now has a row for each.

TestTheHeadServesOnTheDroppedSchema and
TestAnEditsItemsAreCountedAsTheNextLoadCountsThem get a part of their
own, since each took most of the minute of the part that it shared.

Omp-Session: 01a2d4a7-0be4-7f1f-8d9e-f5616fe2b56b
Legion-Role: implementer
