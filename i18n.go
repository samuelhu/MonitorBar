package main

import (
	"os"
	"strings"
)

const (
	langSystem = "system"
	langZH     = "zh"
	langEN     = "en"
)

// lang is the interface language: "zh" or "en". It follows the saved language
// preference or system locale (mygo.App.Locale) at launch; tests keep "zh".
var lang = langZH

// useSystemLanguage picks Chinese or English from a locale such as "zh-Hans".
func useSystemLanguage(locale string) {
	switch {
	case strings.HasPrefix(strings.ToLower(strings.TrimSpace(locale)), "zh"):
		lang = langZH
	case strings.TrimSpace(locale) != "":
		lang = langEN
	}
}

// applyLanguagePreference applies an explicit language override ("zh" or "en")
// or falls back to the system locale when pref is "system" or empty.
func applyLanguagePreference(pref, sysLocale string) {
	switch pref {
	case langZH:
		lang = langZH
	case langEN:
		lang = langEN
	default:
		useSystemLanguage(sysLocale)
	}
}

// tr returns the Chinese or English text.
func tr(zh, en string) string {
	if lang == langEN {
		return en
	}
	return zh
}

// systemLocale is the OS locale string, for CLI modes that have no app loop.
func systemLocale() string {
	for _, key := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
	}
	return ""
}
