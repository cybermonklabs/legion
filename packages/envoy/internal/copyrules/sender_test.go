package copyrules

import "testing"

func TestSenderByIDAloneLeavesATextThatIsNoObjectAndRefusesABrokenOne(t *testing.T) {
	const byteOrderMark = "\ufeff"
	for _, tc := range []struct {
		name, text, want string
		refused          bool
	}{
		{name: "plain words", text: "the build is done", want: "the build is done"},
		{name: "a list", text: `["sender"]`, want: `["sender"]`},
		{name: "no text", text: "", want: ""},
		{name: "a sender with a title", text: `{"message":"hi","sender":{"session_id":"s1","title":"t"}}`, want: `{"message":"hi","sender":{"session_id":"s1"}}`},
		{name: "an object that ends too early", text: ` {"sender":{"session_id":"s1","title":"t"}`, refused: true},
		{name: "an object after a byte order mark", text: byteOrderMark + `{"sender":{"session_id":"s1","title":"t"}}`, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := SenderByIDAlone([]byte(tc.text))
			if (err != nil) != tc.refused || string(got) != tc.want {
				t.Errorf("SenderByIDAlone(%q) = %q, %v, want %q, refused %t", tc.text, got, err, tc.want, tc.refused)
			}
		})
	}
}
