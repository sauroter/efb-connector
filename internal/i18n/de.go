package i18n

// De contains all German translations.
var De = map[string]string{
	// ── Navigation ──
	"nav.brand":        "EFB Connector",
	"nav.dashboard":    "Dashboard",
	"nav.settings":     "Einstellungen",
	"nav.sync_history": "Sync-Verlauf",
	"nav.logout":       "Abmelden",
	"nav.sign_in":      "Anmelden",

	// ── Footer ──
	"footer.impressum": "Impressum",
	"footer.privacy":   "Datenschutz",

	// ── Landing page ──
	"landing.title":              "EFB Connector — Garmin zu Kanu-EFB synchronisieren",
	"landing.meta_description":   "Synchronisiere deine Garmin-Paddelaktivitäten automatisch mit Kanu-EFB. Fahrtenbucheinträge mit Flussdaten erstellen. Kostenlos, sicher, kein Passwort nötig.",
	"landing.hero_title":         "Synchronisiere deine Garmin-Paddelaktivitäten mit Kanu-EFB — automatisch",
	"landing.hero_subtitle":      "EFB Connector lädt deine Paddelaktivitäten von Garmin Connect herunter, überträgt sie zu Kanu-EFB und erstellt Fahrtenbucheinträge mit Flussdaten — jeden Tag, vollautomatisch.",
	"landing.cta":                "Jetzt starten — kostenlos",
	"landing.feat_sync_title":    "Tägliche automatische Synchronisierung",
	"landing.feat_sync_desc":     "Aktivitäten werden jeden Tag um ca. 00:00 UTC von Garmin Connect zu Kanu-EFB synchronisiert. Kein manuelles Hochladen nötig.",
	"landing.feat_trips_title":   "Fahrtenbucheinträge",
	"landing.feat_trips_desc":    "Erstelle automatisch Fahrten in Kanu-EFB aus deinen synchronisierten Tracks, mit vorausgefüllten Start- und Endzeiten.",
	"landing.feat_enrich_title":  "Flussdaten-Anreicherung",
	"landing.feat_enrich_desc":   "Fahrteinträge werden mit Flussabschnitt, Schwierigkeitsgrad und aktuellen Pegelständen von Rivermap angereichert.",
	"landing.feat_auth_title":    "Passwortlose Anmeldung",
	"landing.feat_auth_desc":     "Kein Passwort erstellen oder merken. Melde dich mit einem Magic Link an, der an deine E-Mail gesendet wird.",
	"landing.feat_mfa_title":     "Garmin-MFA-Unterstützung *",
	"landing.feat_mfa_desc":      "Zwei-Faktor-Authentifizierung bei Garmin aktiviert? Kein Problem — gib deinen Verifizierungscode bei der Einrichtung ein und du bist verbunden.",
	"landing.feat_encrypt_title": "Verschlüsselte Zugangsdaten",
	"landing.feat_encrypt_desc":  "Deine Garmin- und EFB-Zugangsdaten werden mit AES-256-GCM verschlüsselt gespeichert. Du kannst sie jederzeit entfernen.",
	"landing.feat_manual_title":  "Manuelle Synchronisierung & Verlauf",
	"landing.feat_manual_desc":   "Starte eine Synchronisierung auf Abruf, synchronisiere einen benutzerdefinierten Zeitraum und sieh dir den vollständigen Sync-Verlauf an.",
	"landing.activities_title":   "Unterstützte Aktivitäten",
	"landing.activities_desc":    "EFB Connector synchronisiert diese Garmin-Aktivitätstypen:",
	"landing.activity_kayaking":  "Kajakfahren",
	"landing.activity_canoeing":  "Kanufahren",
	"landing.activity_sup":       "Stand Up Paddling",
	"landing.activity_rowing":    "Rudern",
	"landing.activity_rafting":   "Wildwasser-Rafting",
	"landing.activity_paddling":  "Paddeln",
	"landing.how_title":          "So funktioniert's",
	"landing.step1_title":        "Anmelden",
	"landing.step1_desc":         "Gib deine E-Mail ein und klicke auf den Magic Link — kein Passwort nötig.",
	"landing.step2_title":        "Konten verbinden",
	"landing.step2_desc":         "Verknüpfe deine Garmin Connect und Kanu-EFB Zugangsdaten. MFA/2FA unterstützt. Verschlüsselt gespeichert.",
	"landing.step3_title":        "Einstellungen wählen",
	"landing.step3_desc":         "Wähle, ob Fahrtenbucheinträge automatisch erstellt und mit Flussdaten angereichert werden sollen.",
	"landing.step4_title":        "Zurücklehnen",
	"landing.step4_desc":         "Deine Aktivitäten werden jeden Tag automatisch synchronisiert. Schau jederzeit ins Dashboard.",
	"landing.cta_footer":         "Keine Kreditkarte. Kein Passwort. Nur deine E-Mail.",
	"landing.beta_note":          "* Beta — funktioniert mit den meisten Authenticator-Apps. Probleme bitte über Feedback melden.",

	// ── Login ──
	"login.title":             "Anmelden — EFB Connector",
	"login.heading":           "Anmelden",
	"login.subtitle":          "Wir senden dir einen Magic Link — kein Passwort nötig.",
	"login.email_label":       "E-Mail-Adresse",
	"login.email_placeholder": "du@beispiel.de",
	"login.submit":            "Login-Link senden",

	// ── Login sent ──
	"login_sent.title":     "E-Mail prüfen — EFB Connector",
	"login_sent.heading":   "E-Mail prüfen",
	"login_sent.message":   "Wir haben einen Login-Link gesendet an",
	"login_sent.expires":   "Der Link ist 15 Minuten gültig.",
	"login_sent.spam":      "Nicht erhalten? Prüfe deinen Spam-Ordner oder",
	"login_sent.try_again": "versuche es erneut",

	// ── Login confirm (magic link landing page) ──
	"login_confirm.title":    "Anmeldung bestätigen — EFB Connector",
	"login_confirm.heading":  "Anmeldung bestätigen",
	"login_confirm.subtitle": "Klicke auf den Button, um die Anmeldung abzuschließen.",
	"login_confirm.submit":   "Anmeldung bestätigen",
	"login_confirm.hint":     "Dieser Zwischenschritt schützt deinen Login-Link vor E-Mail-Sicherheitsscannern, die Links automatisch öffnen, bevor du dazu kommst.",

	// ── Dashboard ──
	"dashboard.title":        "Dashboard — EFB Connector",
	"dashboard.heading":      "Dashboard",
	"dashboard.signed_in_as": "Angemeldet als",

	// ── EFB-Zustimmungs-Banner ──
	"dashboard.efb_consent_required.heading":           "Aktion auf EFB erforderlich",
	"dashboard.efb_consent_required.body":              "EFB verlangt deine Zustimmung zur Track-Nutzungsvereinbarung, bevor Uploads wieder laufen können. Öffne dazu „Meine Tracks“ auf EFB und klicke einmal auf „ich stimme zu“. Die nächste Synchronisation läuft dann automatisch wieder durch.",
	"dashboard.efb_consent_required.open_efb":          "Meine Tracks auf EFB öffnen",
	"dashboard.efb_consent_required.confirm_consented": "Ich habe zugestimmt",

	// ── Banner: Anmeldedaten erneuern ──
	"dashboard.creds_invalid.heading":    "Anmeldung prüfen",
	"dashboard.creds_invalid.body":       "Bei der letzten automatischen Synchronisierung schlug die Anmeldung fehl. Trage die betroffenen Zugangsdaten erneut ein, damit die nächtliche Synchronisierung wieder läuft.",
	"dashboard.creds_invalid.fix_garmin": "Garmin-Zugang prüfen",
	"dashboard.creds_invalid.fix_efb":    "EFB-Zugang prüfen",

	// ── Banner: Tracks hochgeladen, aber keine Fahrtenbuch-Einträge ──
	"dashboard.tracks_no_trips.heading": "Tracks hochgeladen, aber keine Fahrtenbuch-Einträge",
	"dashboard.tracks_no_trips.body":    "Beim letzten Sync wurden deine Garmin-Tracks erfolgreich nach EFB hochgeladen, aber es wurden keine Fahrtenbuch-Einträge (Fahrten) angelegt. Die Option „Automatische Fahrtenerstellung“ ist in deinen Einstellungen deaktiviert.",
	"dashboard.tracks_no_trips.fix":     "Automatische Fahrtenerstellung aktivieren",

	// ── Hinweis-Banner „Keine Wassersport-Aktivitäten gefunden" ──
	// Wird angezeigt, wenn der letzte Sync sauber lief, Garmin aber
	// nichts zurückgegeben hat. Häufigste Ursache: Aktivität auf der Uhr
	// (z.B. Garmin Venu 3 ohne natives Kajak-Profil) wird als „Sonstiges"
	// oder „Cardio" aufgezeichnet.
	"dashboard.no_activities_hint.heading":          "Keine passenden Aktivitäten gefunden",
	"dashboard.no_activities_hint.body":             "Dein letzter Sync lief sauber durch, aber Garmin Connect hat im gewählten Zeitraum keine Kajak-, Kanu-, SUP- oder Ruder-Aktivität geliefert. Wir importieren nur Aktivitäten, die in Garmin als eine dieser Wassersportarten markiert sind.",
	"dashboard.no_activities_hint.types_seen_label": "Diese Aktivitätstypen haben wir stattdessen gesehen:",
	"dashboard.no_activities_hint.howto":            "Falls du eine Kajakfahrt aufgezeichnet hast, sie in Garmin Connect aber als „Sonstiges“ oder „Cardio“ hinterlegt ist: Aktivität öffnen, Stift-Symbol antippen, Aktivitätstyp auf „Kajakfahren“ ändern. Der nächste Sync zieht sie dann automatisch nach.",

	// ── Hinweis-Banner „Durch deine Auswahl gefiltert" ──
	// Gegenstück zum Banner oben: Garmin hat sehr wohl Aktivitäten geliefert,
	// sie wurden aber durch die Sportarten-Auswahl aussortiert. Ohne dieses
	// Banner bekämen z.B. Segler den „ändere den Aktivitätstyp"-Hinweis, was
	// genau das Falsche ist — ihr Aktivitätstyp stimmt bereits.
	"dashboard.filtered_out_hint.heading": "Aktivitäten durch deine Auswahl gefiltert",
	"dashboard.filtered_out_hint.body":    "Garmin Connect hat Aktivitäten geliefert, aber alle gehören zu Sportarten, die in deinen Einstellungen nicht ausgewählt sind. Standardmäßig synchronisieren wir nur Paddelsportarten — Segeln, Windsurfen, Surfen und Motorboot sind ausgeschaltet. Aktiviere die passende Sportart, wenn sie ins EFB soll.",
	"dashboard.filtered_out_hint.fix":     "Sportarten auswählen",
	"dashboard.empty_window_hint.heading": "Keine Aktivitäten im Sync-Zeitraum",
	"dashboard.empty_window_hint.body":    "Garmin Connect hat für die letzten %d Tage gar keine Aktivitäten geliefert. Ältere Fahrten holst du über „Benutzerdefinierten Zeitraum synchronisieren“ unten nach — wähle als Startdatum den Tag nach deiner letzten Fahrt, die schon im EFB ist.",

	// ── Getting started ──
	"setup.heading":            "Erste Schritte",
	"setup.intro":              "Richte dein Konto in vier Schritten ein:",
	"setup.step1":              "Garmin Connect verbinden",
	"setup.step2":              "Kanu-EFB verbinden",
	"setup.step3":              "Einstellungen konfigurieren",
	"setup.step4":              "Erste Synchronisierung starten",
	"setup.configure_heading":  "Einstellungen konfigurieren",
	"setup.auto_create_label":  "EFB-Fahrteinträge automatisch aus synchronisierten Tracks erstellen",
	"setup.auto_create_desc":   "Erstellt Fahrtenbucheinträge (Fahrten) in deinem Kanu-EFB aus synchronisierten Tracks mit Start- und Endzeiten von Garmin.",
	"setup.enrich_label":       "Fahrteinträge mit Flussabschnitt- und Pegeldaten anreichern",
	"setup.enrich_desc":        "Fügt Flussabschnittsname, Schwierigkeitsgrad und aktuellen Wasserstand von Rivermap zu deinen Fahrteinträgen hinzu. Gilt nur bei aktivierter Fahrterstellung.",
	"setup.change_later":       "Du kannst dies jederzeit ändern in den",
	"setup.save_continue":      "Speichern & weiter",
	"setup.first_sync_heading": "Erste Synchronisierung starten",
	"setup.first_sync_desc":    "Alles ist eingerichtet. Synchronisiere jetzt deine aktuellen Garmin-Aktivitäten mit Kanu-EFB.",
	"setup.first_sync_button":  "Erste Synchronisierung starten",

	// ── Sync section ──
	"sync.last_sync":       "Letzte Synchronisierung:",
	"sync.found":           "Gefunden:",
	"sync.synced":          "Synchronisiert:",
	"sync.trips":           "Einträge erstellt:",
	"sync.skipped":         "Übersprungen:",
	"sync.skipped_tooltip": "Bereits in einem früheren Lauf hochgeladen — wird nicht erneut übertragen.",
	"sync.all_on_efb":      "Alles bereits auf EFB",
	"sync.failed":          "Fehlgeschlagen:",
	"sync.error":           "Fehler:",
	"sync.syncing":         "Synchronisiere\u2026",
	"sync.no_runs":         "Noch keine Synchronisierungen.",
	"sync.now":             "Jetzt synchronisieren",
	"sync.daily_info":      "Synchronisiert die letzten %d Tage an Aktivitäten. Nächste automatische Synchronisierung: ~00:00 UTC täglich.",
	"sync.custom_range":    "Benutzerdefinierten Zeitraum synchronisieren",
	"sync.start_date":      "Startdatum",
	"sync.end_date":        "Enddatum",
	"sync.date_range_btn":  "Zeitraum synchronisieren",
	"sync.date_range_info": "Max. Zeitraum: 1 Jahr. Größere Zeiträume können lange dauern. Gleiches Raten-Limit (1 Sync pro Stunde).",
	"sync.connect_both":    "Verbinde Garmin und EFB, um die Synchronisierung zu aktivieren.",

	// ── Connection status ──
	"common.connected":      "Verbunden",
	"common.not_connected":  "Nicht verbunden",
	"common.not_configured": "Nicht konfiguriert",
	"common.needs_reauth":   "Anmeldung prüfen",

	// ── Settings ──
	"settings.title":               "Einstellungen — EFB Connector",
	"settings.heading":             "Einstellungen",
	"settings.subtitle":            "Verbindungen und Einstellungen verwalten.",
	"settings.connections":         "Verbindungen",
	"settings.garmin":              "Garmin Connect",
	"settings.efb":                 "Kanu-EFB",
	"settings.sync_prefs":          "Sync-Einstellungen",
	"settings.auto_create":         "Fahrteinträge automatisch erstellen",
	"settings.auto_create_desc":    "Fahrtenbucheinträge (Fahrten) aus synchronisierten Tracks erstellen",
	"settings.enrich":              "Fahrteinträge anreichern",
	"settings.enrich_desc":         "Flussabschnitt, Schwierigkeitsgrad und Pegeldaten von Rivermap hinzufügen",
	"settings.match_by_name":       "„Sonstiges“-Aktivitäten per Name erkennen",
	"settings.match_by_name_desc":  "Auch in Garmin als „Sonstiges“ oder „Cardio“ markierte Aktivitäten importieren, wenn der Aktivitätsname Kajak/Kanu/SUP/Paddel/Rudern enthält. Praktisch, wenn deine Uhr (z.B. Venu 3) kein eigenes Kajak-Profil hat. Eigene Begriffe kannst du unten ergänzen.",
	"settings.activity_types":      "Sportarten synchronisieren",
	"settings.activity_types_desc": "Garmin führt vom Kajak bis zum Segeln alles unter „Wassersport“. Standardmäßig synchronisieren wir nur die Paddelsportarten — Segeln, Windsurfen/Kitesurfen, Surfen/Wasserski und Motorboot bleiben außen vor. Aktiviere sie, wenn sie doch ins EFB sollen, oder deaktiviere z.B. Rudern, damit nur Paddelkilometer fürs Wanderfahrerabzeichen zählen.",
	"settings.activity_types_save": "Speichern",
	"activity_type.kayak":          "Kajak",
	"activity_type.canoe":          "Kanu",
	"activity_type.paddle":         "Paddeln",
	"activity_type.sup":            "Stand-up Paddling",
	"activity_type.rowing":         "Rudern",
	"activity_type.whitewater":     "Wildwasser",
	"activity_type.sailing":        "Segeln",
	"activity_type.windsurf":       "Windsurfen / Kitesurfen",
	"activity_type.surfing":        "Surfen / Wasserski",
	"activity_type.motorboat":      "Motorboot",
	"activity_type.other_water":    "Sonstiger Wassersport",
	"settings.general":             "Allgemein",
	"settings.language":            "Sprache",
	"settings.language_desc":       "Bevorzugte Sprache wählen",
	"settings.account":             "Konto",
	"settings.delete_account":      "Konto löschen",
	"settings.delete_desc":         "Konto und alle Daten unwiderruflich löschen",
	"settings.delete_confirm":      "Bist du sicher? Dein Konto und alle Daten werden unwiderruflich gelöscht.",

	// ── Settings: eigene Suchbegriffe für die Namenserkennung ──
	"settings.match_by_name_keywords":      "Eigene Suchbegriffe",
	"settings.match_by_name_keywords_desc": "Durch Komma getrennt. Eine „Sonstiges“-Aktivität, deren Name einen dieser Begriffe enthält, wird immer synchronisiert – unabhängig von den Aktivitätstypen unten. Gilt nur, solange der Schalter an ist.",
	"settings.match_by_name_keywords_hint": "z.B. Drachenboot, Outrigger",
	"settings.match_by_name_keywords_save": "Begriffe speichern",

	// ── Garmin settings ──
	"garmin.title":             "Garmin-Einstellungen — EFB Connector",
	"garmin.heading":           "Garmin Connect",
	"garmin.subtitle":          "Verknüpfe dein Garmin-Konto, um Paddelaktivitäten zu synchronisieren.",
	"garmin.current":           "Aktuelle Verbindung",
	"garmin.account":           "Konto:",
	"garmin.remove":            "Verbindung entfernen",
	"garmin.remove_confirm":    "Garmin-Zugangsdaten entfernen?",
	"garmin.update_heading":    "Zugangsdaten aktualisieren",
	"garmin.connect_heading":   "Garmin verbinden",
	"garmin.form_desc":         "Gib deine Garmin Connect E-Mail und dein Passwort ein. Zugangsdaten werden überprüft und verschlüsselt gespeichert.",
	"garmin.email_label":       "E-Mail-Adresse",
	"garmin.email_placeholder": "du@garmin.com",
	"garmin.password_label":    "Passwort",
	"garmin.submit":            "Testen & Speichern",

	// ── MFA-Verifizierung ──
	"settings.mfa_heading":     "Verifizierungscode",
	"settings.mfa_description": "Gib den 6-stelligen Code aus deiner Authenticator-App ein.",
	"settings.mfa_placeholder": "000000",
	"settings.mfa_submit":      "Verifizieren",
	"settings.mfa_cancel":      "Abbrechen",

	// ── EFB settings ──
	"efb.title":                  "EFB-Einstellungen — EFB Connector",
	"efb.heading":                "Kanu-EFB",
	"efb.subtitle":               "Verknüpfe dein Kanu-EFB-Konto, um Aktivitäten hochzuladen.",
	"efb.current":                "Aktuelle Verbindung",
	"efb.username_label_display": "Benutzername:",
	"efb.remove":                 "Verbindung entfernen",
	"efb.remove_confirm":         "EFB-Zugangsdaten entfernen?",
	"efb.update_heading":         "Zugangsdaten aktualisieren",
	"efb.connect_heading":        "Kanu-EFB verbinden",
	"efb.form_desc":              "Gib deinen Kanu-EFB-Benutzernamen und dein Passwort ein. Zugangsdaten werden gegen das Portal geprüft und verschlüsselt gespeichert.",
	"efb.username_label":         "Benutzername",
	"efb.username_placeholder":   "dein-efb-benutzername",
	"efb.password_label":         "Passwort",
	"efb.submit":                 "Testen & Speichern",

	// ── Sync history ──
	"history.title":                 "Sync-Verlauf — EFB Connector",
	"history.heading":               "Sync-Verlauf",
	"history.count":                 "Letzte %d Synchronisierungen.",
	"history.date":                  "Datum",
	"history.trigger":               "Auslöser",
	"history.status":                "Status",
	"history.found":                 "Gefunden",
	"history.synced":                "Synchronisiert",
	"history.trips":                 "Einträge erstellt",
	"history.skipped":               "Übersprungen",
	"history.skipped_tooltip":       "Bereits in einem früheren Lauf hochgeladen — wird nicht erneut übertragen.",
	"history.failed":                "Fehlgeschlagen",
	"history.trigger_manual_custom": "manuell (Zeitraum)",
	"history.no_runs":               "Noch keine Synchronisierungen. Gehe zum Dashboard, um deine erste Synchronisierung zu starten.",

	// ── Feedback ──
	"feedback.cta":                 "Feedback geben",
	"feedback.heading":             "Feedback senden",
	"feedback.category_label":      "Kategorie",
	"feedback.category_general":    "Allgemeines Feedback",
	"feedback.category_bug":        "Fehlermeldung",
	"feedback.category_feature":    "Feature-Wunsch",
	"feedback.message_label":       "Deine Nachricht",
	"feedback.message_placeholder": "Was liegt dir auf dem Herzen?",
	"feedback.cancel":              "Abbrechen",
	"feedback.submit":              "Feedback senden",

	// ── Flash messages ──
	"flash.email_required":                   "Bitte gib deine E-Mail-Adresse ein.",
	"flash.login_rate_limited":               "Zu viele Anmeldeversuche. Bitte versuche es später erneut.",
	"flash.generic_error":                    "Etwas ist schiefgelaufen. Bitte versuche es erneut.",
	"flash.invalid_login_link":               "Ungültiger oder fehlender Login-Link. Bitte fordere einen neuen an.",
	"flash.login_link_expired":               "Dieser Login-Link ist abgelaufen. Bitte fordere einen neuen an.",
	"flash.login_link_used":                  "Dieser Login-Link wurde bereits verwendet. Bitte fordere einen neuen an.",
	"flash.welcome":                          "Willkommen! Lass uns deine Konten verbinden.",
	"flash.logged_out":                       "Du wurdest abgemeldet.",
	"flash.email_password_required":          "E-Mail und Passwort sind erforderlich.",
	"flash.garmin_invalid":                   "Garmin-Zugangsdaten sind ungültig. Bitte überprüfe sie und versuche es erneut.",
	"flash.garmin_unavailable":               "Garmin blockiert vorübergehend Verbindungen. Das löst sich normalerweise innerhalb weniger Minuten — bitte versuche es später erneut. Falls das öfter passiert, prüfe, ob du dich mit derselben E-Mail-Adresse und demselben Passwort auf connect.garmin.com anmelden kannst.",
	"flash.garmin_mfa_invalid":               "Ungültiger Verifizierungscode. Bitte gib deine Zugangsdaten erneut ein und versuche es noch einmal.",
	"flash.garmin_mfa_expired":               "Verifizierungssitzung abgelaufen. Bitte gib deine Zugangsdaten erneut ein.",
	"flash.save_credentials_failed":          "Zugangsdaten konnten nicht gespeichert werden. Bitte versuche es erneut.",
	"flash.garmin_saved":                     "Garmin-Zugangsdaten erfolgreich gespeichert.",
	"flash.delete_credentials_failed":        "Zugangsdaten konnten nicht gelöscht werden.",
	"flash.garmin_removed":                   "Garmin-Zugangsdaten entfernt.",
	"flash.username_password_required":       "Benutzername und Passwort sind erforderlich.",
	"flash.efb_invalid":                      "EFB-Zugangsdaten sind ungültig. Bitte überprüfe sie und versuche es erneut.",
	"flash.efb_saved":                        "EFB-Zugangsdaten erfolgreich gespeichert.",
	"flash.efb_removed":                      "EFB-Zugangsdaten entfernt.",
	"flash.efb_consent_still_required":       "Es sieht so aus, als hättest du noch nicht zugestimmt. Bitte klicke auf EFB auf „ich stimme zu“ und versuche es erneut.",
	"flash.efb_consent_confirmed":            "Vielen Dank! Deine Zustimmung wurde erkannt — die Synchronisation läuft jetzt.",
	"flash.efb_consent_recheck_failed":       "Verbindung zu EFB fehlgeschlagen. Bitte versuche es in ein paar Minuten erneut.",
	"flash.efb_consent_recheck_rate_limited": "Du hast in der letzten Stunde schon mehrfach geprüft. Bitte warte einen Moment, bevor du es erneut versuchst.",
	"flash.save_preferences_failed":          "Einstellungen konnten nicht gespeichert werden. Bitte versuche es erneut.",
	"flash.save_setting_failed":              "Einstellung konnte nicht gespeichert werden. Bitte versuche es erneut.",
	"flash.name_keywords_invalid":            "Begriffe nicht gespeichert: höchstens 20 Einträge mit je 2–40 Zeichen, durch Komma getrennt.",
	"flash.delete_account_failed":            "Konto konnte nicht gelöscht werden. Bitte versuche es erneut.",
	"flash.account_deleted":                  "Dein Konto und alle Daten wurden gelöscht.",
	"flash.sync_rate_limited":                "Du kannst nur einmal pro Stunde synchronisieren. Bitte versuche es später erneut.",
	"flash.invalid_start_date":               "Ungültiges Startdatum-Format.",
	"flash.invalid_end_date":                 "Ungültiges Enddatum-Format.",
	"flash.start_before_end":                 "Das Startdatum muss vor dem Enddatum liegen.",
	"flash.date_range_exceeded":              "Der Zeitraum darf 365 Tage nicht überschreiten.",
	"flash.sync_started":                     "Synchronisierung gestartet. Dies kann einige Minuten dauern.",
	"flash.feedback_sent":                    "Vielen Dank für dein Feedback!",
	"flash.feedback_message_required":        "Bitte gib eine Nachricht ein.",
	"flash.feedback_message_too_long":        "Nachricht ist zu lang (max. 2000 Zeichen).",
	"flash.feedback_rate_limited":            "Du hast heute zu viel Feedback gesendet. Bitte versuche es morgen erneut.",

	// ── Email: shared chrome ──
	"email.common.greeting": "Hallo,",
	"email.common.regards":  "Viele Grüße",

	// ── Email: magic link ──
	"email.magic_link.subject":     "Dein EFB Connector Login-Link",
	"email.magic_link.intro":       "Klicke auf den folgenden Link, um dich bei EFB Connector anzumelden:",
	"email.magic_link.cta":         "Bei EFB Connector anmelden",
	"email.magic_link.expiry_note": "Dieser Link ist 15 Minuten gültig.",

	// ── Email: EFB consent required ──
	"email.efb_consent.subject":     "EFB Connector: Bitte Track-Nutzungsvereinbarung bestätigen",
	"email.efb_consent.body_intro":  "EFB hat in Version 2026.1 eine einmalige Zustimmung zur anonymisierten Verwendung deiner Tracks eingeführt. Solange diese Zustimmung fehlt, werden Uploads vom EFB-Portal stillschweigend abgelehnt — die Synchronisation läuft, kommt aber nicht durch.",
	"email.efb_consent.body_action": "Bitte öffne dazu deine Track-Übersicht auf eFB und klicke einmalig auf „ich stimme zu“:",
	"email.efb_consent.cta":         "Meine Tracks auf eFB öffnen",
	"email.efb_consent.body_outro":  "Danach läuft die nächste geplante Synchronisation automatisch wieder durch — du musst hier nichts weiter tun.",

	// ── Email: Garmin upgrade notification ──
	"email.garmin_upgrade.subject":     "EFB Connector: Garmin-Integration aktualisiert",
	"email.garmin_upgrade.intro":       "wir haben die Garmin-Integration des EFB Connectors aktualisiert, um eine bessere Kompatibilität mit Garmin Connect sicherzustellen.",
	"email.garmin_upgrade.body_action": "Deine Verbindung wird beim nächsten Sync automatisch neu aufgebaut. Falls dabei Probleme auftreten, kannst du deine Garmin-Zugangsdaten unter dem folgenden Link neu eingeben:",
	"email.garmin_upgrade.cta":         "Garmin-Einstellungen öffnen",

	// ── Email: Garmin reconnect required ──
	"email.garmin_reconnect.subject":     "EFB Connector: Bitte Garmin neu verbinden",
	"email.garmin_reconnect.body_intro":  "Garmin akzeptiert die im EFB Connector gespeicherte Anmeldung nicht mehr. Deine Aktivitäten werden deshalb zurzeit nicht zu eFB übertragen.",
	"email.garmin_reconnect.body_action": "Bitte gib deine Garmin-Zugangsdaten in den Einstellungen erneut ein:",
	"email.garmin_reconnect.cta":         "Garmin neu verbinden",
	"email.garmin_reconnect.body_outro":  "Danach läuft die nächtliche Synchronisierung wieder, sie erfasst aber nur die letzten Tage. Für ältere Fahrten musst du eventuell eine manuelle Synchronisierung starten: auf dem Dashboard über „Benutzerdefinierten Zeitraum synchronisieren“.",

	// ── Email: feedback notification (admin-facing) ──
	// Translator note: `email.feedback.subject` (%s) and
	// `email.feedback.user_id_label` (%d) are format strings — both
	// MUST keep their verb. Dropping it produces a broken admin
	// notification ("…(MISSING)…") that ships verbatim.
	"email.feedback.subject":        "EFB Connector Feedback [%s]",
	"email.feedback.from_label":     "Von:",
	"email.feedback.user_id_label":  "Benutzer #%d",
	"email.feedback.category_label": "Kategorie:",
	"email.feedback.message_label":  "Nachricht:",

	// Diagnose-Block, der automatisch an Feedback-E-Mails angehängt wird.
	// `diag_activity_counts` ist ein Format-String: found=%d synced=%d
	// skipped=%d failed=%d.
	"email.feedback.diagnostics_heading":   "Diagnose",
	"email.feedback.diag_ok":               "ok",
	"email.feedback.diag_invalid":          "Zugangsdaten ungültig",
	"email.feedback.diag_no_credentials":   "nicht konfiguriert",
	"email.feedback.diag_consent_required": "Zustimmungs-Sperre aktiv",
	"email.feedback.diag_last_sync":        "Letzter Sync-Lauf",
	"email.feedback.diag_no_syncs":         "Noch keine Sync-Läufe.",
	"email.feedback.diag_activity_counts":  "gefunden=%d synchronisiert=%d übersprungen=%d fehlgeschlagen=%d",
}
