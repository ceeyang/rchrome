package main

import "testing"

func TestChromeMajor(t *testing.T) {
	for in, want := range map[string]int{"136.0.7103.114": 136, "158": 158, "": 0, "x.1": 0} {
		if got := chromeMajor(in); got != want {
			t.Errorf("chromeMajor(%q) = %d, want %d", in, got, want)
		}
	}
}
