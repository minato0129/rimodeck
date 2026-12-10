package main

import "testing"

func TestNormalizePdfName(t *testing.T) {
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"発表資料", "発表資料.pdf", true},
		{"発表資料.pdf", "発表資料.pdf", true},
		{"  slides.PDF  ", "slides.pdf", true},
		{"a(1)", "a(1).pdf", true},
		{"", "", false},
		{"   ", "", false},
		{".pdf", "", false},
		{"..", "", false},
		{"../x", "", false},
		{`a\b`, "", false},
		{"a:b", "", false},
		{"a\nb", "", false},
		{"資料#2", "", false},
		{"100%", "", false},
	}
	for _, c := range cases {
		got, err := normalizePdfName(c.in)
		if (err == nil) != c.ok || got != c.want {
			t.Errorf("normalizePdfName(%q) = (%q, %v), want (%q, ok=%v)", c.in, got, err, c.want, c.ok)
		}
	}
}
