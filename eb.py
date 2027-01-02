import os
S=os.environ['TMPDIR']+'/st/'
def e(f, pairs):
    s=open(S+f).read()
    for a,b in pairs:
        assert s.count(a)==1,(f,s.count(a),a[:60]); s=s.replace(a,b)
    open(S+f,'w').write(s)
e('body3.md',[
('- **Proven by:** the runs under "Verification".','''  - A stored comment, message or question keeps the blocks it was stored with. The drain that gives a copied message its links finds the blocks of the message where they are stored, and divides no text again.
- **Proven by:** the runs under "Verification".'''),
('|The suites @SUITES@|','''|`TestStoredItemsKeepTheirBlocksAcrossTheSwitch`: a comment and a message with the blocks of an older release, and a question, read and indexed again with another codec, with the Go code again, and with both at one time|`@HEAD@`|@R@|
|`TestACopiedMessageKeepsTheBlocksItWasStoredWith`: the texts that the drain records for a message with such blocks|`@HEAD@`|@R@|
|`small-text-readers.test.ts` and the small-text cases of the Go readers, with the three smaller points of the review of #22218|`@HEAD@`|@R@|
|The suites @SUITES@|'''),
])
e('body4.md',[
('  - A write reads its text before','''  - The index of a document can read its text with the codec too: which references stand in code, and which in the `answer` or `selected` value of a question's opening line. No caller gives it the codec yet. The task that moves the stored versions does (`reading-stored`).
  - A write reads its text before'''),
('|The suites @SUITES@|','''|`TestADocumentHoldsTheReferencesOutsideTheAnswersThatTheCodecFinds`: an answer that the codec finds drops the reference in it, no answer keeps both, and a codec that cannot answer gives an error and no reference|`@HEAD@`|@R@|
|The suites @SUITES@|'''),
])
