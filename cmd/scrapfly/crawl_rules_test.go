package main

import (
	"strings"
	"testing"
)

// The rules of the file reach the body in the order of the file.
func TestCrawlStartExtractionRulesFile(t *testing.T) {
	for _, tc := range []struct{ name, file, want string }{
		{"precise first", `{"/products/featured": {"type": "model"}, "/products/*": {"type": "prompt"}}`, `"extraction_rules":{"/products/featured":{"type":"model"},"/products/*":{"type":"prompt"}}`},
		{"general first", `{"/products/*": {"type": "prompt"}, "/products/featured": {"type": "model"}}`, `"extraction_rules":{"/products/*":{"type":"prompt"},"/products/featured":{"type":"model"}}`},
		{"pattern twice", `{"/a": {"type": "model"}, "/b": {}, "/a": {"type": "prompt"}}`, `"extraction_rules":{"/a":{"type":"prompt"},"/b":{}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sent, _, err := runCrawlCmd(t, newCrawlStartCmd, `{"crawler_uuid":"01HX7K4","status":"PENDING"}`,
				"https://web-scraping.dev/products", "--extraction-rules-file", tempFile(t, "rules.json", tc.file))
			if err != nil {
				t.Fatal(err)
			}

			if body := sent["_body"].(string); !strings.Contains(body, tc.want) {
				t.Errorf("body %s does not hold %s", body, tc.want)
			}
		})
	}
}

func TestCrawlStartExtractionRulesFileEmpty(t *testing.T) {
	for _, file := range []string{`{}`, `null`} {
		sent, _, err := runCrawlCmd(t, newCrawlStartCmd, `{"crawler_uuid":"01HX7K4","status":"PENDING"}`,
			"https://web-scraping.dev/products", "--extraction-rules-file", tempFile(t, "rules.json", file))
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}

		if rules, found := sent["extraction_rules"]; found {
			t.Errorf("%s: extraction_rules %v sent", file, rules)
		}
	}
}

func TestCrawlStartExtractionRulesFileRefused(t *testing.T) {
	for _, file := range []string{`[]`, `{"/a": {}`, `{"/a": {}} x`} {
		sent, _, err := runCrawlCmd(t, newCrawlStartCmd, `{}`,
			"https://web-scraping.dev/products", "--extraction-rules-file", tempFile(t, "rules.json", file))

		if err == nil || !strings.Contains(err.Error(), "parse --extraction-rules-file") {
			t.Errorf("%s: err = %v", file, err)
		}
		if sent != nil {
			t.Errorf("%s: a request was sent: %v", file, sent)
		}
	}
}
