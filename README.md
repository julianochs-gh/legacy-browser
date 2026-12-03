# LegacyBrowser

Ein abgesicherter Lese-Browser für **Android 4.0+ (ARMv7)**, auch auf alten Kerneln (2.6.x).

Die alte Browser-Engine von Android 4 bekommt seit Jahren keine Sicherheitsupdates. LegacyBrowser lässt sie
deshalb nie direkt ins Internet: Eine kleine Engine (Go) läuft auf dem Handy, holt jede Seite selbst und gibt
nur eine entschärfte Fassung an die Anzeige weiter.

- **TLS 1.2/1.3** mit aktuellen Stammzertifikaten, strikte Zertifikatsprüfung
- **DNS-over-HTTPS** (Cloudflare, Quad9, Google)
- **HTTPS-Only**: unverschlüsselte Seiten nur nach Warnung
- **Kein JavaScript**, keine Plugins, keine iframes; alle Links laufen über die Engine
- **Bilder werden neu kodiert** (Go-Decoder → JPEG/PNG), damit alte Bild-Decoder nie Fremddaten sehen
- Werbe-/Tracking-Server gesperrt, Referer nur als Ursprung, Do-Not-Track/GPC
- Ansichten: Normal, Einfach, Lesemodus; Lesezeichen, Verlauf, Downloads, Schriftgröße

**Grenzen:** Seiten, die JavaScript brauchen (YouTube, Maps, Webmail, soziale Netzwerke), funktionieren nicht.
Für Online-Banking und Zahlungen ein aktuelles Gerät verwenden.

**Download:** Releases → `latest` → `LegacyBrowser.apk` (automatisch von GitHub Actions gebaut).
