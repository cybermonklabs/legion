package main

import "testing"

func TestListsChangedClaimsAtHeadLines(t *testing.T) {
	src := []byte("package p\nimport \"testing\"\n// A request refuses before its inbox subscribes.\nfunc TestRequest(t *testing.T) {\n t.Error(\"request subscribed before refusing\")\n}\n")
	got, err := claims("request_test.go", src, map[int]bool{3: true, 5: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Line != 3 || got[1].Line != 5 || got[0].Test != "TestRequest" {
		t.Fatalf("claims = %#v", got)
	}
	got, err = claims("request_test.go", src, map[int]bool{2: true})
	if err != nil || len(got) != 0 {
		t.Fatalf("unchanged claims = %#v, %v", got, err)
	}
}

func TestDiffTracksHeadLineNumbers(t *testing.T) {
	got, err := addedLines("@@ -10,2 +10,3 @@\n-old\n+first\n+second\n keep\n@@ -40 +41 @@\n-old\n+new\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || !got[10] || !got[11] || !got[41] {
		t.Fatalf("lines = %v", got)
	}
}
