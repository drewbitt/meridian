# Google Health setup

1. In a Google Cloud project, enable the Google Health API. [Google Health setup](https://developers.google.com/health/setup)
2. In Google Auth Platform, configure the audience and add the `https://www.googleapis.com/auth/googlehealth.sleep.readonly` scope under **Data Access**.
3. Create a **Web application** OAuth client. Add the exact redirect URI shown in Meridian **Settings**, such as `http://127.0.0.1:8090/auth/google-health/callback`. Use a public HTTPS origin for deployed instances and HTTP only for loopback development. Leave **Authorized JavaScript origins** empty.
4. Set `GOOGLE_HEALTH_CLIENT_ID` and `GOOGLE_HEALTH_CLIENT_SECRET` in your Compose `.env` and restart Meridian. For a personal installation, you can also enter the credentials in **Settings**.
5. Select **Connect** in Meridian and approve read-only sleep access.

Set **Site URL** in Meridian to the public origin of your instance, without a path. A reverse proxy can terminate HTTPS and forward HTTP to Meridian privately. Google checks the public redirect URI, including its scheme, host, port, and path.

Add your Google account as a test user while the OAuth app is in **Testing**. Testing refresh tokens expire after seven days. Published unverified apps can show a warning and have a lifetime user cap. Public distribution with this restricted scope requires Google's verification. Keep your OAuth secret, `.env`, and backups private.

The first connection requests today and the previous 30 calendar days. The 30-minute poll rereads today and the previous three days to catch late device records.
