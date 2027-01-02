import sys,re; sys.path.insert(0,'/legion/scratch/tmp/own-rules')
from ed import *
F='comment_trials_test.go'
ed(F,('trialText(paragraphs...)','trialParagraphs(paragraphs...)'),('trialText(sentences...)','trialParagraphs(sentences...)'),
('func trialText(paragraphs ...*Node) *Node {','''func parseTrialText(t *testing.T, markdown string) *Node {
	t.Helper()
	return recordedWithIDs(t, markdown+"\\n", counterBlockIDs())
}

func trialParagraphs(paragraphs ...*Node) *Node {'''))
