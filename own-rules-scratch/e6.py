from ed import *
f='scattered_replace_bench_test.go'
ed(f,('want := scatteredReplacement(t, strings.Repeat("a\\n\\n", 2*runs))','want := scatteredReplacement(t, paragraphsOf(slices.Repeat([]string{"a"}, 2*runs)...))'),
('''	merged := strings.Repeat("a\\n\\n", editedIndex) + "a from the peer\\n\\n" + strings.Repeat("a\\n\\n", 2*runs-editedIndex-1)
	if !got.Equal(scatteredReplacement(t, merged).Node()) {''','''	merged := slices.Repeat([]string{"a"}, 2*runs)
	merged[editedIndex] = "a from the peer"
	if !got.Equal(paragraphsOf(merged...)) {'''),
('	"fmt"\n','	"fmt"\n	"slices"\n'),
('alternatingDocument(t testing.TB, blocks int)','alternatingDocument(t testing.TB, blocks int)'))
