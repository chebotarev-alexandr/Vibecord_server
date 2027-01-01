package main

import (
	"embed"
	"io/fs"
)

//go:embed assets/sounds/*.wav
var builtinSoundFS embed.FS

func builtinSoundFiles() fs.FS {
	sub, err := fs.Sub(builtinSoundFS, "assets/sounds")
	if err != nil {
		return builtinSoundFS
	}
	return sub
}

// builtinSounds — «Рекомендуемые звуки», доступны в любом сервере без загрузки.
var builtinSounds = []*Sound{
	{ID: "builtin:quack", Name: "quack", Emoji: "🦆", URL: "/files/builtin/quack.wav", Builtin: true},
	{ID: "builtin:sad-horn", Name: "sad horn", Emoji: "🎺", URL: "/files/builtin/sad-horn.wav", Builtin: true},
	{ID: "builtin:ba-dum-tss", Name: "ba dum tss", Emoji: "🥁", URL: "/files/builtin/ba-dum-tss.wav", Builtin: true},
	{ID: "builtin:digidigi", Name: "дигидиги", Emoji: "🧐", URL: "/files/builtin/digidigi.wav", Builtin: true},
	{ID: "builtin:zigizigi", Name: "зиги зиги", Emoji: "💵", URL: "/files/builtin/zigizigi.wav", Builtin: true},
	{ID: "builtin:dobri", Name: "Добри", Emoji: "👻", URL: "/files/builtin/dobri.wav", Builtin: true},
}

func builtinSoundByID(id string) *Sound {
	for _, s := range builtinSounds {
		if s.ID == id {
			return s
		}
	}
	return nil
}
